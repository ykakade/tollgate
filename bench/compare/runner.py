"""Run closed-loop gateway trials on Linux. All gateway traffic stays local."""

import argparse
import contextlib
import datetime
import json
import os
import resource
import platform
import shutil
import socket
from pathlib import Path
import signal
import subprocess as sp
import time
import urllib.error
import urllib.request

HERE = Path(__file__).resolve().parent
CONFIG = HERE / "config"
BIN = Path(os.environ.get("COMPARE_BIN", Path.home() / "src/tmp/tollgate-compare/bin"))
INSTALL = Path.home() / "src/tmp/tollgate-competitor-bench"
CPUS = "0,2,4,6"
MOCK = "http://127.0.0.1:18090"
IMAGES = {
    "kong": "kong/kong-gateway:3.16.0.4-debian",
    "bifrost": "maximhq/bifrost:v2.7.0-amd64",
}
KEY = "tg_JBAzFoB29ggAwxCDEP0DXi7QnuACrtfJS7lIarAm7Rt"
choices = ["direct", "tollgate", "litellm", "portkey", *IMAGES]


def launch(stack, args, env=None):
    proc = sp.Popen(
        args,
        stdout=sp.DEVNULL,
        stderr=sp.DEVNULL,
        start_new_session=True,
        cwd=BIN.parent,
        env=os.environ | (env or {}),
    )

    def stop():
        if proc.poll() is None:
            os.killpg(proc.pid, signal.SIGTERM)
            try:
                proc.wait(timeout=15)
            except sp.TimeoutExpired:
                os.killpg(proc.pid, signal.SIGKILL)
                proc.wait()

    stack.callback(stop)
    return proc


def ready(proc, url, key, headers):
    body = b'{"model":"gpt-bench","messages":[{"role":"user","content":"hi"}]}'
    req = urllib.request.Request(
        url + "/v1/chat/completions",
        data=body,
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + key,
            **headers,
        },
    )
    for _ in range(120):
        if proc.poll() is not None:
            raise RuntimeError(f"{url} process exited with {proc.returncode}")
        try:
            with urllib.request.urlopen(req, timeout=2) as response:
                payload = json.load(response)
                message = payload["choices"][0]["message"]["content"]
            if message != "Hello from the Tollgate fake provider.":
                raise ValueError(f"unexpected completion {message!r}")
            return payload["id"]
        except urllib.error.HTTPError as exc:
            raise RuntimeError(
                f"{url} returned HTTP {exc.code}: {exc.read(500)!r}"
            ) from exc
        except (urllib.error.URLError, TimeoutError):
            time.sleep(0.5)
    raise RuntimeError(f"{url} did not become ready")


def gateway(stack, name):
    headers = {}
    key = "mock"
    env = {}
    if name == "tollgate":
        args = [BIN / "tollgate", "serve", "-config", CONFIG / "tollgate.yaml"]
        port, key = 18080, KEY
    elif name == "litellm":
        exe = INSTALL / "litellm/bin/litellm"
        if not exe.is_file():
            return
        port, key = 18081, "sk-bench"
        args = [
            exe,
            "--config",
            CONFIG / "litellm.yaml",
            "--host",
            "127.0.0.1",
            "--port",
            str(port),
            "--num_workers",
            "4",
        ]
        env = {
            "LITELLM_MODE": "PRODUCTION",
            "LITELLM_LOG": "ERROR",
            "LITELLM_LOCAL_MODEL_COST_MAP": "True",
        }
    elif name == "portkey":
        pkg = INSTALL / "portkey/node_modules/@portkey-ai/gateway/package.json"
        if not pkg.is_file():
            return
        entry = json.loads(pkg.read_text())["bin"]
        exe = pkg.parent / (
            next(iter(entry.values())) if isinstance(entry, dict) else entry
        )
        port = 8787
        if not exe.is_file() or not shutil.which("node"):
            return
        args = ["node", exe, "--headless"]
        env = json.loads((CONFIG / "portkey.json").read_text())
        headers = {
            "x-portkey-provider": "openai",
            "x-portkey-custom-host": MOCK + "/v1",
        }
    else:
        image = IMAGES[name]
        try:
            if sp.run(
                ["docker", "image", "inspect", image], capture_output=True
            ).returncode:
                return
        except FileNotFoundError:
            return
        container = f"tollgate-compare-{name}-{os.getpid()}"
        args = [
            "docker",
            "run",
            "--rm",
            "--pull=never",
            "--name",
            container,
            "--log-driver=none",
            "--network=host",
            "--cpuset-cpus",
            CPUS,
        ]
        if name == "kong":
            port = 18082
            for var in [
                "KONG_DATABASE=off",
                "KONG_DECLARATIVE_CONFIG=/bench.yaml",
                "KONG_PROXY_LISTEN=127.0.0.1:18082",
                "KONG_ADMIN_LISTEN=off",
                "KONG_PROXY_ACCESS_LOG=off",
                "KONG_ANONYMOUS_REPORTS=off",
                "KONG_NGINX_WORKER_PROCESSES=4",
            ]:
                args.extend(["-e", var])
            args.extend(["-v", f"{CONFIG}/kong.yaml:/bench.yaml:ro", image])
        else:
            port = 8080
            args.extend(
                [
                    "-e",
                    "BIFROST_HOST=127.0.0.1",
                    "-v",
                    f"{CONFIG}/bifrost.json:/app/data/config.json:ro",
                    image,
                ]
            )
        stack.callback(sp.run, ["docker", "stop", container], capture_output=True)
    check_port(port)
    proc = launch(stack, ["taskset", "-c", CPUS, *args], env)
    url = f"http://127.0.0.1:{port}"
    ready(proc, url, key, headers)
    before = ready(proc, MOCK, "mock", {})
    ready(proc, url, key, headers)
    after = ready(proc, MOCK, "mock", {})
    if int(after.split("-")[-1]) - int(before.split("-")[-1]) != 2:
        raise RuntimeError(f"{name} did not produce exactly one upstream completion")
    return url, key, headers


def check_port(port):
    with socket.socket() as sock:
        if sock.connect_ex(("127.0.0.1", port)) == 0:
            raise RuntimeError(f"loopback port {port} is already in use")


def child_cpu_seconds():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def metadata():
    cpu = next(
        line.split(":", 1)[1].strip()
        for line in Path("/proc/cpuinfo").read_text().splitlines()
        if line.startswith("model name")
    )
    return {
        "commit": sp.check_output(["git", "rev-parse", "HEAD"], text=True).strip(),
        "go": sp.check_output(["go", "version"], text=True).strip(),
        "kernel": platform.release(),
        "cpu": cpu,
        "proxy_cpus": CPUS,
        "mock_cpus": "8-13",
        "load_cpus": "14-19",
        "warmup_seconds": 10,
        "measured_seconds": 30,
        "repeats": 5,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("targets", nargs="+", choices=choices)
    args = parser.parse_args()
    with contextlib.ExitStack() as stack:
        check_port(18090)
        proc = launch(
            stack,
            [
                "taskset",
                "-c",
                "8-13",
                BIN / "fakeprovider",
                "-listen",
                "127.0.0.1:18090",
            ],
        )
        ready(proc, MOCK, "mock", {})
        routes = {"direct": (MOCK, "mock", {})}
        proxies = []
        for name in dict.fromkeys(args.targets):
            if name == "direct":
                continue
            route = gateway(stack, name)
            if route is None:
                print(
                    f"Skipping {name}: pinned executable or image unavailable",
                    flush=True,
                )
                continue
            routes[name] = route
            proxies.append(name)
            print(f"{name}: verified completion and one upstream request", flush=True)
        if not proxies and "direct" not in args.targets:
            return
        date = datetime.date.today().isoformat()
        out = HERE / "results" / date
        out.mkdir(parents=True, exist_ok=True)
        raw = out / ("-".join(args.targets) + ".jsonl")
        if raw.exists():
            stamp = datetime.datetime.now().strftime("%H%M%S-%f")
            raw = raw.with_stem(raw.stem + "-" + stamp)
        raw.touch(exist_ok=False)
        raw.with_suffix(".machine.json").write_text(
            json.dumps(metadata(), indent=2) + "\n"
        )
        for repeat in range(5):
            ordered = (
                proxies[repeat % len(proxies) :] + proxies[: repeat % len(proxies)]
                if proxies
                else []
            )
            for size in (1024, 102400):
                for c in (1, 8, 64):
                    sequence = ["direct"]
                    for name in ordered:
                        sequence.extend((name, "direct"))
                    for i, target in enumerate(sequence):
                        url, key, headers = routes[target]
                        flags = [
                            item
                            for k, v in headers.items()
                            for item in ("-header", k + ": " + v)
                        ]
                        scenario = f"{repeat + 1}/{size}/{c}/{i}"
                        start_cpu = child_cpu_seconds()
                        start_time = time.monotonic()
                        completed = sp.run(
                            [
                                "taskset",
                                "-c",
                                "14-19",
                                BIN / "loadgen",
                                "run",
                                "-api",
                                "openai",
                                "-url",
                                url,
                                "-key",
                                key,
                                "-model",
                                "gpt-bench",
                                "-target",
                                target,
                                "-scenario",
                                scenario,
                                "-body-bytes",
                                str(size),
                                "-c",
                                str(c),
                                "-warmup",
                                "10s",
                                "-duration",
                                "30s",
                                "-out",
                                "-",
                                *flags,
                            ],
                            check=True,
                            stdout=sp.PIPE,
                            text=True,
                        )
                        row = json.loads(completed.stdout)
                        row["generator_cpu_cores_including_warmup_and_reporting"] = (
                            child_cpu_seconds() - start_cpu
                        ) / (time.monotonic() - start_time)
                        with raw.open("a") as data:
                            data.write(json.dumps(row, separators=(",", ":")) + "\n")
        sp.run(["python3", "-B", HERE / "summary.py", raw], check=True)


if __name__ == "__main__":
    main()
