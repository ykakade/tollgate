"""Run paired gateway trials on Linux. All gateway traffic stays local.

The compare suite sends OpenAI chat completions to a mock with no delay.
The overhead suite repeats the archived gateway overhead benchmark: an
Anthropic mix with a first token after 300 ms. The proxy suite repeats the
anthropic-c1 scenario of the archived proxy benchmark.
"""

import argparse
import contextlib
import datetime
import json
import os
import resource
import platform
import shutil
import socket
import threading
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
choices = ["direct", "tollgate", "tollgate-quickstart", "litellm", "portkey", *IMAGES]
ANTHROPIC_MODEL = "claude-sonnet-5-5"
MIX = "stream-small:4,stream-large:4,small:1,large:1"
SUITES = {
    "compare": {"repeats": 5, "warmup": "10s", "duration": "30s", "mock": []},
    "overhead": {
        "repeats": 3,
        "warmup": "3s",
        "duration": "20s",
        "mock": ["-first-token-delay", "300ms", "-token-interval", "20ms"],
        "upstream": "fake provider, first token after 300ms, then one token each 20ms",
        "scenarios": {
            "mix-c16": ["-c", "16"],
            "mix-c128": ["-c", "128"],
            "mix-r200": ["-rate", "200", "-c", "1024"],
            "mix-r1000": ["-rate", "1000", "-c", "1024"],
        },
        "load": ["-mix", MIX, "-body-bytes", "102400"],
    },
    "proxy": {
        "repeats": 3,
        "warmup": "3s",
        "duration": "15s",
        "mock": [],
        "upstream": "fake provider, no delay",
        "scenarios": {"anthropic-c1": ["-c", "1"]},
        "load": [],
    },
}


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


def anthropic_check(url, key, headers, model, stream):
    """Send one Anthropic Messages request and check the reply."""
    body = json.dumps(
        {
            "model": model,
            "max_tokens": 16,
            "stream": stream,
            "messages": [{"role": "user", "content": "hi"}],
        }
    ).encode()
    req = urllib.request.Request(
        url + "/v1/messages",
        data=body,
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + key,
            **headers,
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as response:
            text = response.read().decode()
    except urllib.error.HTTPError as exc:
        raise RuntimeError(
            f"{url} returned HTTP {exc.code} for an Anthropic request: {exc.read(500)!r}"
        ) from exc
    if stream:
        if "event: content_block_delta" not in text or "message_stop" not in text:
            raise ValueError(f"{url} sent an Anthropic stream without deltas: {text[:300]!r}")
    elif json.loads(text)["content"][0]["text"] != "Hello from the Tollgate fake provider.":
        raise ValueError(f"{url} sent an unexpected Anthropic reply: {text[:300]!r}")


def gateway(stack, name, streamed=True):
    headers = {}
    key = "mock"
    env = {}
    container = None
    anthropic = None
    if name == "tollgate":
        args = [BIN / "tollgate", "serve", "-config", CONFIG / "tollgate.yaml"]
        port, key = 18080, KEY
    elif name == "tollgate-quickstart":
        # The usage file and the price table are relative to the
        # configuration, so the copies go in the scratch directory.
        work = BIN.parent / "quickstart"
        work.mkdir(exist_ok=True)
        shutil.copy(CONFIG / "pricing.yaml", work / "pricing.yaml")
        shutil.copy(CONFIG / "tollgate-quickstart.yaml", work / "tollgate.yaml")
        args = [BIN / "tollgate", "serve", "-config", work / "tollgate.yaml"]
        port, key = 18083, KEY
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
        anthropic = {
            "headers": {
                "x-portkey-provider": "anthropic",
                "x-portkey-custom-host": MOCK + "/v1",
            }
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
            anthropic = {"path": "/anthropic"}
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
    anthropic = anthropic or {}
    a_url = url + anthropic.get("path", "")
    a_headers = anthropic.get("headers", headers)
    before = ready(proc, MOCK, "mock", {})
    anthropic_check(a_url, key, a_headers, ANTHROPIC_MODEL, False)
    if streamed:
        anthropic_check(a_url, key, a_headers, ANTHROPIC_MODEL, True)
    after = ready(proc, MOCK, "mock", {})
    if int(after.split("-")[-1]) - int(before.split("-")[-1]) != 2 + streamed:
        raise RuntimeError(
            f"{name} did not send exactly one upstream request for each Anthropic request"
        )
    pid, cgroup = proc.pid, None
    if container:
        cid = sp.check_output(
            ["docker", "inspect", "-f", "{{.State.Pid}} {{.Id}}", container], text=True
        ).split()
        pid = int(cid[0])
        cgroup = Path(f"/sys/fs/cgroup/system.slice/docker-{cid[1]}.scope")
        if not (cgroup / "cpu.stat").is_file():
            cgroup = None
    return {
        "openai": (url, key, headers),
        "anthropic": (a_url, key, a_headers),
        "pid": pid,
        "cgroup": cgroup,
    }


def check_port(port):
    with socket.socket() as sock:
        if sock.connect_ex(("127.0.0.1", port)) == 0:
            raise RuntimeError(f"loopback port {port} is already in use")


def child_cpu_seconds():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def metadata(suite):
    cpu = next(
        line.split(":", 1)[1].strip()
        for line in Path("/proc/cpuinfo").read_text().splitlines()
        if line.startswith("model name")
    )
    cfg = SUITES[suite]
    return {
        "suite": suite,
        "commit": sp.check_output(["git", "rev-parse", "HEAD"], text=True).strip(),
        "go": sp.check_output(["go", "version"], text=True).strip(),
        "kernel": platform.release(),
        "cpu": cpu,
        "proxy_cpus": CPUS,
        "mock_cpus": "8-13",
        "load_cpus": "14-19",
        "mock_flags": cfg["mock"],
        "warmup_seconds": int(cfg["warmup"].rstrip("s")),
        "measured_seconds": int(cfg["duration"].rstrip("s")),
        "repeats": cfg["repeats"],
    }


class CgroupSampler:
    """Sample the CPU time and the memory of a container cgroup.

    It is a cross-check of the process tree sample of the load generator.
    The CPU time includes the warmup, so it is the mean over the trial.
    """

    def __init__(self, path):
        self.path, self.peak = path, 0
        self.stop_event = threading.Event()
        self.cpu0, self.t0 = self.cpu_usec(), time.monotonic()
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.thread.start()

    def cpu_usec(self):
        for line in (self.path / "cpu.stat").read_text().splitlines():
            if line.startswith("usage_usec "):
                return int(line.split()[1])
        return 0

    def loop(self):
        while not self.stop_event.wait(0.1):
            self.peak = max(self.peak, int((self.path / "memory.current").read_text()))

    def stop(self):
        self.stop_event.set()
        self.thread.join()
        seconds = time.monotonic() - self.t0
        return {
            "cpu_cores_including_warmup": (self.cpu_usec() - self.cpu0) / 1e6 / seconds,
            "peak_memory_mib": self.peak / 2**20,
        }


def loadgen(raw, target, scenario, route, extra, cfg, pid=None, cgroup=None):
    url, key, headers = route
    flags = [item for k, v in headers.items() for item in ("-header", k + ": " + v)]
    if pid:
        flags += ["-pid", str(pid)]
    start_cpu = child_cpu_seconds()
    start_time = time.monotonic()
    sampler = CgroupSampler(cgroup) if cgroup else None
    completed = sp.run(
        [
            "taskset",
            "-c",
            "14-19",
            BIN / "loadgen",
            "run",
            "-url",
            url,
            "-key",
            key,
            "-target",
            target,
            "-scenario",
            scenario,
            "-warmup",
            cfg["warmup"],
            "-duration",
            cfg["duration"],
            "-out",
            "-",
            *extra,
            *flags,
        ],
        check=True,
        stdout=sp.PIPE,
        text=True,
    )
    row = json.loads(completed.stdout)
    if sampler:
        row["cgroup"] = sampler.stop()
    row["generator_cpu_cores_including_warmup_and_reporting"] = (
        child_cpu_seconds() - start_cpu
    ) / (time.monotonic() - start_time)
    with raw.open("a") as data:
        data.write(json.dumps(row, separators=(",", ":")) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--suite", choices=list(SUITES), default="compare")
    parser.add_argument("targets", nargs="+", choices=choices)
    args = parser.parse_args()
    cfg = SUITES[args.suite]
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
                *cfg["mock"],
            ],
        )
        ready(proc, MOCK, "mock", {})
        api = "openai" if args.suite == "compare" else "anthropic"
        gateways = {"direct": {"openai": (MOCK, "mock", {}), "anthropic": (MOCK, "mock", {}), "pid": None, "cgroup": None}}
        proxies = []
        for name in dict.fromkeys(args.targets):
            if name == "direct":
                continue
            # Only the overhead suite sends streamed requests.
            route = gateway(stack, name, streamed=args.suite != "proxy")
            if route is None:
                print(
                    f"Skipping {name}: pinned executable or image unavailable",
                    flush=True,
                )
                continue
            gateways[name] = route
            proxies.append(name)
            print(
                f"{name}: verified the OpenAI and Anthropic replies, with one upstream request each",
                flush=True,
            )
        if not proxies and "direct" not in args.targets:
            return
        date = datetime.date.today().isoformat()
        out = HERE / "results" / date
        out.mkdir(parents=True, exist_ok=True)
        stem = "-".join(args.targets)
        if args.suite != "compare":
            stem = args.suite + "-" + stem
        raw = out / (stem + ".jsonl")
        if raw.exists():
            stamp = datetime.datetime.now().strftime("%H%M%S-%f")
            raw = raw.with_stem(raw.stem + "-" + stamp)
        raw.touch(exist_ok=False)
        raw.with_suffix(".machine.json").write_text(
            json.dumps(metadata(args.suite), indent=2) + "\n"
        )
        if args.suite == "compare":
            cells = [
                (f"{size}/{c}", ["-api", "openai", "-model", "gpt-bench", "-body-bytes", str(size), "-c", str(c)])
                for size in (1024, 102400)
                for c in (1, 8, 64)
            ]
        else:
            cells = [
                (name, ["-api", "anthropic", "-model", ANTHROPIC_MODEL, "-upstream", cfg["upstream"], *cfg["load"], *load])
                for name, load in cfg["scenarios"].items()
            ]
        for repeat in range(cfg["repeats"]):
            ordered = (
                proxies[repeat % len(proxies) :] + proxies[: repeat % len(proxies)]
                if proxies
                else []
            )
            for cell, extra in cells:
                sequence = ["direct"]
                for name in ordered:
                    sequence.extend((name, "direct"))
                for i, target in enumerate(sequence):
                    g = gateways[target]
                    measure = args.suite != "compare"
                    loadgen(
                        raw,
                        target,
                        f"{repeat + 1}/{cell}/{i}",
                        g[api],
                        extra,
                        cfg,
                        g["pid"] if measure else None,
                        g["cgroup"] if measure else None,
                    )
        sp.run(["python3", "-B", HERE / "summary.py", raw], check=True)


if __name__ == "__main__":
    main()
