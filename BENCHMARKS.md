# Benchmarks

This page compares the proxy overhead of Tollgate and the LiteLLM proxy. It gives the added latency, the throughput, the CPU time, and the memory of each proxy. Both proxies send requests to the same local mock upstream, so the benchmark needs no API key and costs no money.

## Summary

Tollgate added 0.2 ms to the median request. The LiteLLM proxy added 5.8 ms. With 4 CPU cores, Tollgate completed 90 times more requests each second than LiteLLM with 4 workers, and it used 1/93 of the CPU time for each request. At idle, Tollgate used 23 MiB of memory, and one LiteLLM worker used 403 MiB.

| Measurement | Tollgate | LiteLLM, 1 worker | LiteLLM, 4 workers |
| --- | ---: | ---: | ---: |
| Added latency p50, Anthropic API | 0.18 ms | 5.83 ms | 5.88 ms |
| Added latency p50, Anthropic API, streamed | 0.28 ms | 8.48 ms | 8.63 ms |
| Added latency p50, 100 KiB request body | 0.98 ms | 5.94 ms | 6.01 ms |
| Added latency p50, OpenAI API | 0.20 ms | 5.46 ms | 5.49 ms |
| Throughput on 4 cores, 64 requests in flight | 53,674 req/s | 167 req/s | 593 req/s |
| CPU time for each request, 64 in flight | 72 µs | 6,017 µs | 6,714 µs |
| Idle memory (PSS) | 22.6 MiB | 403 MiB | 1,821 MiB |
| Peak memory under load (PSS) | 150 MiB | 420 MiB | 1,840 MiB |

The throughput, CPU and peak memory rows are from the `anthropic-c64` scenario. The [results](#results) have all the scenarios and percentiles.

A real provider takes from 300 ms to many seconds for each request. So in real use, 6 ms of added latency is a small part of the total time. The CPU time and the memory are more important: they set the size of the machine that a given request rate needs. Read the [limits of this benchmark](#limits-of-this-benchmark) before you use these numbers.

The [gateway overhead benchmark](docs/benchmark.md) measures the latency and the time to first token that Tollgate adds over a fake provider with realistic delays. Run it with `make bench`.

## What the benchmark measures

| Metric | Definition |
| --- | --- |
| Added latency | The latency through the proxy minus the latency of the same scenario without a proxy (the `direct` row). The latency starts before the request and stops after the last body byte. |
| TTFB | The time to the first byte of the response body. Only the streamed scenarios show it. |
| Throughput | The completed requests each second with 64 requests in flight. Each worker sends its next request when the previous one is complete. |
| CPU µs/req | The user and system CPU time of all the proxy processes, divided by the number of requests. It comes from `/proc/<pid>/stat`. |
| RSS and PSS | The resident memory of all the proxy processes. RSS counts shared pages one time for each process. PSS divides the shared pages between the processes, so PSS is the better number for LiteLLM with 4 workers. |

## Method

The script `bench/run.sh` starts these processes on one machine:

- **The mock upstream.** It is the [fake provider](cmd/fakeprovider) of this repository. It speaks the Anthropic Messages API and the OpenAI Chat Completions API, and it returns a fixed 6-token reply with no delay. So all the latency above the `direct` row comes from the proxy.
- **The proxy.** Each target runs alone, one after the other:
  - `direct`: no proxy. The load generator sends to the mock upstream. This is the baseline.
  - `tollgate`: Tollgate from this commit, with [`bench/tollgate.yaml`](bench/tollgate.yaml). It has the controls of the Claude Code quick start: key authentication, a hard month budget and a hard session budget, a derived session ID, and one usage event in a JSONL file for each request. It also writes one access log line for each request.
  - `litellm`: the LiteLLM proxy with [`bench/litellm/config.yaml`](bench/litellm/config.yaml) and 1 worker, the LiteLLM default. It has a master key and no database. It uses the settings of the [LiteLLM production guide](https://docs.litellm.ai/docs/proxy/prod) that apply without a database: `LITELLM_MODE=PRODUCTION`, `LITELLM_LOG=ERROR`, `disable_error_logs`, and uvicorn on uvloop.
  - `litellm-4w`: the same LiteLLM configuration with 4 workers, one for each CPU of the proxy.
- **The load generator.** It is [`bench/loadgen`](bench/loadgen), a Go program. It keeps a fixed number of requests in flight on keep-alive connections, and it checks the status and the body of each response. It counts a request only if the request starts and ends in the measurement window.

The script gives each process its own CPUs with `taskset`. Each proxy gets the same 4 physical cores, without their hyper-thread siblings. The mock upstream and the load generator use other cores, so they do not take CPU time from the proxy. Tollgate sets `GOMAXPROCS` from these CPUs. The CPU sets are in the machine details below.

Each scenario sends requests for 3 s of warmup, then measures for 15 s. The idle memory is the memory after start and 18 test requests, before the first scenario.

| Scenario | API | Streamed | In flight | Request body |
| --- | --- | --- | ---: | --- |
| `anthropic-c1` | Anthropic `/v1/messages` | No | 1 | 145 bytes |
| `anthropic-stream-c1` | Anthropic `/v1/messages` | Yes | 1 | 144 bytes |
| `anthropic-100k-c1` | Anthropic `/v1/messages` | No | 1 | 100 KiB system prompt, as in a coding agent session |
| `openai-c1` | OpenAI `/v1/chat/completions` | No | 1 | 137 bytes |
| `anthropic-c64` | Anthropic `/v1/messages` | No | 64 | 145 bytes |
| `anthropic-stream-c64` | Anthropic `/v1/messages` | Yes | 64 | 144 bytes |
| `openai-c64` | OpenAI `/v1/chat/completions` | No | 64 | 137 bytes |

The scenarios with 1 request in flight measure the added latency without queues. The scenarios with 64 requests in flight measure the throughput and the memory under load.

## Machine

The run of 2026-11-28 used this machine. The script wrote these details to [`bench/results/machine.txt`](bench/results/machine.txt).

```text
date: 2026-11-28T23:05:19Z
tollgate commit: c367f67 (with local changes)
cpu: 12th Gen Intel(R) Core(TM) i7-12700
logical cpus: 20
memory: 15 GiB
kernel: Linux 6.12.107+deb13-amd64
os: Debian GNU/Linux 13 (trixie)
cpu governor: powersave
load average at start: 1.03 2.99 3.12
go: go1.27.4 linux/amd64
python: 3.13.5
litellm: 1.109.1
uvicorn: 0.54.0
uvloop: 0.23.0
proxy cpus: 0,2,4,6
upstream cpus: 8-13
loadgen cpus: 14-19
litellm workers (litellm-4w): 4
duration: 15s measured after 3s warmup, for each scenario
```

The binaries are from commit `c367f67`. At the time of the run, the only uncommitted change was the `CHANGELOG.md` entry of this benchmark, so the code is the same as the commit.
The results do not include the changes after that commit, for example runaway agent detection, which is now on by default. Run `make bench-litellm` to measure the current code.

The machine is a desktop computer. Other processes ran on it during the benchmark, and the CPU governor was `powersave`. Turbo boost was on. The CPU sets keep the proxy off the CPUs of the mock upstream and the load generator, but other processes could use any CPU.

## Results

These are the results of one run on the machine above. The raw results are in [`bench/results/results.jsonl`](bench/results/results.jsonl), one JSON line for each target and scenario. `go run ./bench/loadgen report -in bench/results/results.jsonl` makes these tables from that file.

The `direct` row of each scenario is the baseline without a proxy. In the load scenarios, the `direct` throughput is the limit of the mock upstream and the load generator on their CPUs. It is not a limit of a proxy. Tollgate used all of its 4 cores in the load scenarios, so its throughput is the limit of Tollgate on 4 cores. LiteLLM with 1 worker used 1 core, because one Python worker runs on one core.

The CPU time for each request of Tollgate is higher with 1 request in flight than with 64. A probable cause is the Go scheduler, which uses CPU time for a short period before an idle thread sleeps. The CPU time of LiteLLM is almost equal to its added latency, so the overhead of LiteLLM is CPU work in each request, not a wait.

### anthropic-c1

anthropic API, not streamed, 1 in flight, 145-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 99565 | 0.148 | 0.172 | 0.251 | 0.560 | - | - | - | 0 |
| tollgate | 44625 | 0.330 | 0.381 | 0.583 | 1.529 | +0.182 | +0.332 | 395 | 0 |
| litellm | 2468 | 5.977 | 6.400 | 6.900 | 8.868 | +5.828 | +6.649 | 5883 | 0 |
| litellm-4w | 2387 | 6.025 | 7.261 | 7.704 | 8.028 | +5.877 | +7.453 | 6121 | 0 |

### anthropic-stream-c1

anthropic API, streamed, 1 in flight, 144-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | TTFB p50 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 61685 | 0.250 | 0.295 | 0.367 | 0.725 | - | - | 0.150 | - | 0 |
| tollgate | 31083 | 0.525 | 0.584 | 0.751 | 1.408 | +0.276 | +0.383 | 0.354 | 561 | 0 |
| litellm | 1692 | 8.731 | 10.839 | 11.757 | 13.046 | +8.482 | +11.390 | 6.150 | 8599 | 0 |
| litellm-4w | 1642 | 8.881 | 11.130 | 12.743 | 14.023 | +8.632 | +12.376 | 7.188 | 8867 | 0 |

### anthropic-100k-c1

anthropic API, not streamed, 1 in flight, 103940-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 24830 | 0.572 | 0.724 | 1.212 | 1.382 | - | - | - | 0 |
| tollgate | 9234 | 1.555 | 1.949 | 4.251 | 7.350 | +0.984 | +3.039 | 1724 | 0 |
| litellm | 2270 | 6.509 | 6.984 | 7.541 | 7.836 | +5.937 | +6.329 | 6335 | 0 |
| litellm-4w | 2191 | 6.583 | 7.822 | 8.368 | 10.854 | +6.012 | +7.155 | 6581 | 0 |

### openai-c1

openai API, not streamed, 1 in flight, 137-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 96649 | 0.149 | 0.175 | 0.247 | 0.561 | - | - | - | 0 |
| tollgate | 42419 | 0.345 | 0.396 | 0.588 | 1.246 | +0.196 | +0.341 | 422 | 0 |
| litellm | 2638 | 5.610 | 6.024 | 6.463 | 6.758 | +5.461 | +6.216 | 5481 | 0 |
| litellm-4w | 2568 | 5.643 | 6.631 | 7.071 | 7.447 | +5.494 | +6.824 | 5654 | 0 |

### anthropic-c64

anthropic API, not streamed, 64 in flight, 145-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 226079 | - | 0.212 | 1.168 | - | - | - | - | 0 |
| tollgate | 53674 | 23.7% | 0.908 | 5.671 | 3.84 | 72 | 150.1 | 150.0 | 0 |
| litellm | 167 | 0.1% | 373.436 | 398.151 | 1.00 | 6017 | 425.0 | 419.6 | 0 |
| litellm-4w | 593 | 0.3% | 93.596 | 161.830 | 3.98 | 6714 | 2001.7 | 1839.7 | 0 |

### anthropic-stream-c64

anthropic API, streamed, 64 in flight, 144-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 79612 | - | 0.521 | 4.155 | - | - | - | - | 0 |
| tollgate | 42109 | 52.9% | 1.217 | 6.488 | 3.84 | 92 | 146.4 | 146.4 | 0 |
| litellm | 107 | 0.1% | 567.779 | 672.202 | 1.01 | 9434 | 469.2 | 463.7 | 0 |
| litellm-4w | 359 | 0.5% | 193.594 | 265.066 | 3.65 | 10197 | 2054.0 | 1892.0 | 0 |

### openai-c64

openai API, not streamed, 64 in flight, 137-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 229356 | - | 0.210 | 1.142 | - | - | - | - | 0 |
| tollgate | 54825 | 23.9% | 0.899 | 5.428 | 3.89 | 71 | 148.7 | 148.7 | 0 |
| litellm | 177 | 0.1% | 350.172 | 432.430 | 1.00 | 5670 | 469.2 | 463.8 | 0 |
| litellm-4w | 618 | 0.3% | 96.388 | 152.470 | 3.90 | 6302 | 2056.8 | 1894.7 | 0 |

### Idle memory

Memory after start and a few test requests, before the first scenario.

| Target | Processes | RSS MiB | PSS MiB |
| --- | ---: | ---: | ---: |
| tollgate | 1 | 22.6 | 22.6 |
| litellm | 1 | 408.7 | 403.3 |
| litellm-4w | 6 | 1983.3 | 1821.4 |

### Variation between runs

An earlier run on the same machine, with the same code, gave LiteLLM numbers within 5% of the numbers above. The Tollgate numbers changed more:

| Tollgate | Earlier run | This run |
| --- | ---: | ---: |
| Added latency p50, the three scenarios with a small body and 1 in flight | 0.02 ms to 0.09 ms | 0.18 ms to 0.28 ms |
| Added latency p50, `anthropic-100k-c1` | 0.85 ms | 0.98 ms |
| Added latency p99, `anthropic-c1` | 3.98 ms | 0.33 ms |
| Throughput, the three load scenarios | 41,736 to 52,038 req/s | 42,109 to 54,825 req/s |

Short delays from other processes and changes of the CPU frequency have the largest effect on numbers below 1 ms. This page shows the run with the higher Tollgate latency p50. Use the p50 values to compare the proxies, and use the p99 values only as an indication.

## Limits of this benchmark

- The mock upstream answers in microseconds. A real provider takes from 300 ms to many seconds for each request. So in real use, the proxy overhead is a small part of the total latency for both proxies. The overhead matters more for the CPU and the memory that each proxy needs at a given request rate.
- The two proxies do different work. Tollgate checks budgets and writes a usage event and an access log line for each request. In this run, the usage file and the access log were 3.7 GB together. LiteLLM translates each request into its internal format and back, and it calculates the cost. Neither proxy has a database or Redis in this benchmark.
- LiteLLM has other server options, such as Gunicorn and Granian, and its guide recommends more processes or pods for more traffic. This benchmark uses the default uvicorn server.
- The tables show one run on a desktop machine with other processes and CPU frequency scaling. See [variation between runs](#variation-between-runs). Compare the targets of one run, and do not compare numbers from different machines.
- The load generator, the proxy and the mock upstream share one machine and the loopback interface.

## Run the benchmark

Prerequisites:

- Linux, because the load generator reads `/proc` for the CPU time and the memory
- Go, the version in [`go.mod`](go.mod)
- [uv](https://docs.astral.sh/uv/), to install LiteLLM
- `taskset` from util-linux, and `curl`
- 3 GiB of free memory, and 5 GiB of free disk space for LiteLLM and the Tollgate logs and usage file
- 20 logical CPUs for the default CPU sets. On a different CPU, set the CPU sets that the next section shows.

1. Stop other processes that use much CPU.

2. Run the benchmark:

   ```sh
   make bench-litellm
   ```

   The script builds Tollgate, the fake provider and the load generator. It installs LiteLLM into `bench/.work` from the locked file [`bench/litellm/requirements.txt`](bench/litellm/requirements.txt), and it checks the hash of each package. Then it runs each target and each scenario. A full run takes approximately 10 min.

3. Read the tables in `bench/results/report.md`, and the machine details in `bench/results/machine.txt`.

Result: `bench/results/results.jsonl` has one line for each scenario and target, and one idle memory line for each proxy.

If a target does not start, read its log in `bench/.work/logs`. If the load generator shows errors, the result line has the first error in `first_error`.

### Options

Set these environment variables to change the run:

| Variable | Default | Description |
| --- | --- | --- |
| `BENCH_TARGETS` | `direct tollgate litellm litellm-4w` | The targets to run. |
| `BENCH_DURATION` | `15s` | The measurement time of each scenario. |
| `BENCH_WARMUP` | `3s` | The warmup time of each scenario. |
| `BENCH_CONCURRENCY` | `64` | The requests in flight of the load scenarios. |
| `BENCH_LARGE_BODY_BYTES` | `102400` | The system prompt size of `anthropic-100k-c1`. |
| `LITELLM_WORKERS` | `4` | The LiteLLM workers of `litellm-4w`. |
| `PROXY_CPUS` | `0,2,4,6` | The CPUs of the proxy, in `taskset -c` format. |
| `UPSTREAM_CPUS` | `8-13` | The CPUs of the mock upstream. |
| `LOADGEN_CPUS` | `14-19` | The CPUs of the load generator. |
| `BENCH_WORK` | `bench/.work` | The work directory, with the binaries, LiteLLM, and the logs. |
| `BENCH_RESULTS` | `bench/results` | The directory of the results. |

To find the CPUs that share a physical core, run `lscpu -e`. Give the proxy one CPU from each of 4 cores. Do not give the hyper-thread siblings of these CPUs to the other processes.

To use a different LiteLLM version, change [`bench/litellm/requirements.in`](bench/litellm/requirements.in), and make the locked file again with the command at the top of `requirements.txt`.
