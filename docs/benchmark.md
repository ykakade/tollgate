# Gateway overhead benchmark

This page measures the latency that Tollgate adds to each request. The load generator sends the same mix of Anthropic requests two times: direct to a fake provider, and through Tollgate. The fake provider waits a fixed time before the first token and between tokens, as a real model does. So the difference between the two runs is the overhead of the gateway.

The benchmark needs no API key and costs no money. The [comparison](comparison.md) puts these numbers next to other gateways.

![Tollgate added at most 0.74 ms to the median time to first token](assets/bench.svg)

The benchmark harness was removed. The [last commit with the harness](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench) includes the [run instructions](https://github.com/ykakade/tollgate/blob/cf548f8da554840e073dc20e4494484d58619509/docs/benchmark.md#run-the-benchmark).

## Summary

In the run of 2026-11-29, Tollgate added 0.5 ms to 0.7 ms to the median time to first token (TTFT), and 1.2 ms to 3.3 ms at p99. The fake provider sends the first token after 300 ms, so the median overhead is about 0.2% of the TTFT. No request failed.

| Measurement | Result |
| --- | --- |
| Added TTFT, p50 | +0.52 ms to +0.74 ms |
| Added TTFT, p90 | +0.94 ms to +1.37 ms |
| Added TTFT, p99 | +1.19 ms to +3.31 ms |
| Added total latency, p50 | +0.44 ms to +0.82 ms |
| Added total latency, p99 | +1.10 ms to +2.96 ms |
| Errors | 0 of 30,912 requests through Tollgate |
| Tollgate CPU at 1,000 requests each second | 1.27 cores, 1.3 ms of CPU time for each request |
| Tollgate memory | 19 MiB RSS at idle, 166 MiB peak at 1,000 requests each second |

Each range covers the four scenarios below. Read the [limits](#limits) before you use these numbers.

## What the benchmark measures

| Metric | Definition |
| --- | --- |
| Latency | The time from the start of the request to the last body byte. |
| TTFT | The time from the start of the request to the first token event: `content_block_delta` for the Anthropic API. Only streamed requests have a TTFT. |
| Added latency, added TTFT | The percentile through the gateway minus the same percentile of the `direct` run. The upstream delays are fixed, so the difference is the gateway. |
| Throughput | The completed requests each second in the measurement window. |
| Error rate | The failed requests divided by all requests. A request fails if the status is not 200, or the body does not end correctly. |
| CPU, RSS | The CPU time and the resident memory of the gateway process tree, from `/proc/<pid>/stat` and `/proc/<pid>/status`. |

In the fixed-rate scenarios, each request has a scheduled start time. The timings start at that time, not at the send time. So if the gateway is slow and requests wait in the load generator, the wait is part of the latency.

## Method

[`bench/overhead.sh`](https://github.com/ykakade/tollgate/blob/cf548f8da554840e073dc20e4494484d58619509/bench/overhead.sh) starts these processes on one machine:

- **The fake provider.** It is [`cmd/fakeprovider`](../cmd/fakeprovider) with `-first-token-delay 300ms -token-interval 20ms`. Each reply has 6 output tokens, so a request takes about 400 ms.
- **Tollgate.** It is built from the same commit, with [`bench/tollgate.yaml`](https://github.com/ykakade/tollgate/blob/cf548f8da554840e073dc20e4494484d58619509/bench/tollgate.yaml) and the memory store. The configuration has the controls of the Claude Code quick start: key authentication, a month budget and a session budget, a usage event in a JSONL file for each request, and an access log line for each request. Runaway agent detection is on, as by default.
- **The load generator.** It is [`bench/loadgen`](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench/loadgen), a Go program with only the standard library.

Each request is one of four kinds. The weights are those of a coding agent: most requests are streamed, and half have a large context.

| Kind | Share | Streamed | Request body |
| --- | ---: | --- | --- |
| `stream-small` | 40% | Yes | 144 bytes |
| `stream-large` | 40% | Yes | 100 KiB system prompt |
| `small` | 10% | No | 145 bytes |
| `large` | 10% | No | 100 KiB system prompt |

The sequence of kinds comes from a fixed seed. So the direct run and the gateway run send the same requests in the same order.

| Scenario | Load |
| --- | --- |
| `mix-c16` | 16 requests in flight. Each worker sends its next request when the previous one ends. |
| `mix-c128` | 128 requests in flight. |
| `mix-r200` | 200 requests each second on a fixed schedule. |
| `mix-r1000` | 1,000 requests each second on a fixed schedule, approximately 400 in flight. |

Each scenario sends requests for 3 s of warmup, then measures for 20 s. The script runs all the scenarios direct, then all the scenarios through Tollgate. A full run takes approximately 4 min.

## Machine

The script wrote these details to [`testdata/bench/machine.txt`](../testdata/bench/machine.txt):

```text
date: 2026-11-29T15:58:55Z
tollgate commit: 2b5a6cd (with local changes)
cpu: 12th Gen Intel(R) Core(TM) i7-12700
cores: 12 physical, 20 logical
memory: 15 GiB
kernel: Linux 6.12.107+deb13-amd64
os: Debian GNU/Linux 13 (trixie)
cpu governor: powersave
load average at start: 1.36 3.60 2.62
go: go1.27.4 linux/amd64
target: tollgate
tollgate store: memory
upstream: fake provider, first token after 300ms, then one token each 20ms
mix: stream-small:4,stream-large:4,small:1,large:1, large body 102400 bytes of extra system prompt
scenarios: c16 c128 r200 r1000, at most 1024 in flight in the rN scenarios
proxy cpus: 0,2,4,6
upstream cpus: 8-13
loadgen cpus: 14-19
duration: 20s measured after 3s warmup, for each scenario and target
```

The local changes were the new load generator files in [`bench/`](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench). The Tollgate code is the code of commit `2b5a6cd`.

Tollgate had 4 physical cores (CPUs 0, 2, 4 and 6, without their hyper-thread siblings). The fake provider and the load generator had other CPUs, so they did not take CPU time from Tollgate. The machine is a desktop computer, and other processes ran during the run.

## Results

These are the results of one run. The raw results are in [`testdata/bench/results.jsonl`](../testdata/bench/results.jsonl), one JSON line for each target and scenario. All the tables are in [`testdata/bench/report.md`](../testdata/bench/report.md). The `report` command of the [load generator](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench/loadgen) made them from the JSON lines.

Added by Tollgate, in milliseconds:

| Scenario | Added p50 | Added p90 | Added p99 | Added TTFT p50 | Added TTFT p90 | Added TTFT p99 | Error rate |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `mix-c16` | +0.67 | +0.92 | +1.49 | +0.74 | +1.37 | +2.01 | 0.00% |
| `mix-c128` | +0.44 | +0.67 | +2.49 | +0.60 | +0.94 | +1.81 | 0.00% |
| `mix-r200` | +0.61 | +0.69 | +1.10 | +0.52 | +0.94 | +1.19 | 0.00% |
| `mix-r1000` | +0.82 | +1.22 | +2.96 | +0.55 | +1.07 | +3.31 | 0.00% |

Direct and through Tollgate:

| Scenario | Target | req/s | p50 ms | p99 ms | TTFT p50 ms | TTFT p99 ms | CPU cores | Peak RSS MiB |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `mix-c16` | direct | 38.4 | 404.29 | 406.82 | 301.40 | 303.12 | - | - |
| `mix-c16` | tollgate | 38.4 | 404.96 | 408.31 | 302.13 | 305.13 | 0.07 | 57.2 |
| `mix-c128` | direct | 308.6 | 403.38 | 407.71 | 301.27 | 304.78 | - | - |
| `mix-c128` | tollgate | 307.2 | 403.82 | 410.20 | 301.88 | 306.59 | 0.41 | 100.1 |
| `mix-r200` | direct | 200.0 | 403.61 | 406.16 | 301.54 | 303.16 | - | - |
| `mix-r200` | tollgate | 200.0 | 404.22 | 407.25 | 302.06 | 304.36 | 0.29 | 82.8 |
| `mix-r1000` | direct | 1000.0 | 402.75 | 405.64 | 301.30 | 303.19 | - | - |
| `mix-r1000` | tollgate | 1000.0 | 403.57 | 408.60 | 301.85 | 306.50 | 1.27 | 165.5 |

Most of the CPU time is for the requests with a 100 KiB body. Tollgate reads the whole request body before it sends the request: to find the model, to estimate the cost for the budget, and to check for a runaway agent. The [LiteLLM comparison](../BENCHMARKS.md), with small bodies only, used 72 µs of CPU time for each request.

## Limits

- **Loopback.** All the processes are on one machine and talk over the loopback interface. A real network adds its own latency, the same with and without a gateway. TLS to the provider is not part of the benchmark.
- **A fake provider.** Its delays are exact, and it sends a short reply of 6 tokens. A real provider varies by hundreds of milliseconds from request to request, so in real use the gateway overhead is much smaller than the noise.
- **One machine, one run.** The numbers below 1 ms change between runs, because of other processes and CPU frequency changes. The CPU governor was `powersave`. Compare the targets of one run, and do not compare numbers from different machines.
- **The memory store.** Tollgate used the memory store. With the Redis store, each request also waits for Redis. This run did not measure Redis. Set `BENCH_REDIS_URL` to add a `tollgate-redis` target.
- **Anthropic API only.** The mix has no OpenAI requests and no tool use.
- **Percentile differences.** The added p99 is the p99 through the gateway minus the p99 direct. It is not the p99 of the added time of each request. The p99 values come from 768 to 20,000 requests, so the p99 of the small scenarios is less certain.
- **Memory results.** The memory numbers on this page come from the run of 2026-11-29. That run used commit `2b5a6cd`, before Tollgate released the request body when the response starts. A new run can show lower memory with open streams.

The archived harness can use the fake provider as the target to measure the noise floor.
