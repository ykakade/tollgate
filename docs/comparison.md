# Comparison with other AI gateways

This page compares Tollgate with four other AI gateways on the features that matter for coding agents. It also gives the speed numbers that were measured with the [gateway overhead benchmark](benchmark.md).

Tollgate does a few things, on purpose. The other gateways do much more: they support many more providers, they have hosted plans, and they have more enterprise controls. If you need those, Tollgate is not a good fit.

Each cell about another gateway comes from the documentation or the source code of that project. The [sources](#sources) list the file or page of each claim. A `?` means that the sources do not say. "Not in docs" means that the documentation that we read does not describe the feature. The project can still have it. Corrections are welcome.

The data is from November 2026: LiteLLM at commit `709b27e268` (2026-11-07), Bifrost at commit `edc4f8d3c` (2026-11-12), and the Portkey and Kong documentation as of 2026-11-29.

## Features

| | Tollgate | LiteLLM proxy | Portkey gateway (open source) | Bifrost | Kong AI Gateway |
| --- | --- | --- | --- | --- | --- |
| Runtime | One static Go binary, or a Docker image | Python, with `pip` or Docker [L1] | Node.js with `npx`, Docker, or Cloudflare Workers [P1] | Go, started with `npx` or Docker [B1] | Kong Gateway with AI plugins, self-managed or in Konnect [K1] |
| Hosted option | No | Yes, a hosted proxy [L1] | Yes, Portkey Cloud [P2] | ? | Yes, Konnect and Dedicated Cloud Gateways [K1] |
| Providers | 4 provider kinds: Anthropic, Claude on Vertex AI, OpenAI, Ollama | 100+ [L1] | 45+ [P2] | 23+ [B2] | 17 in `ai-proxy` [K2] |
| Session budget | Yes. A hard budget reserves the estimated cost before the request and refuses with HTTP 402. | Yes, `max_budget_per_session` for agents. It adds the cost after each call, and refuses the next request with HTTP 429 [L2]. | Not in docs. Budgets are for each provider integration and workspace, on the Enterprise plan and for select Pro customers [P3]. | Not in docs. Budgets are for each virtual key, team, customer and provider. A request that goes over a budget blocks the next request [B3]. | Not in docs. Token and cost limits for each consumer, with HTTP 429. The cost counts on the next request. Enterprise only [K3]. |
| Failover before the first byte | Yes. Up to 10 ordered targets. No retry after the first byte. | Yes, fallbacks. Also a fallback in the middle of a stream [L3]. | Yes, fallback on any non-2xx status, and up to 5 retries [P4] | Yes, retries across keys and fallbacks to other providers [B4] | Yes, in `ai-proxy-advanced`. Enterprise only [K4]. |
| Sticky routing for the prompt cache | Yes, for each session | Yes, a prompt caching check and deployment affinity [L4] | Sticky load balancing on hash fields. It needs Redis across instances [P5]. | Not in docs | Consistent hashing on header values. Enterprise only [K4]. |
| Streams passed byte for byte | Yes, unless redaction or a budget cutoff changes them | ? | ? The docs say that it translates between formats [P6]. | No. Integrations convert to and from the Bifrost format [B5]. | ? |
| Anthropic Messages and OpenAI Chat Completions | Yes, each in its native format, with no translation | Yes [L5] | Yes [P6] | Yes, through integration routes such as `/anthropic` [B5] | Yes. `llm_format: anthropic` from 3.10 [K2] |
| OpenAI Responses API | Yes | Yes [L5] | Yes [P6] | Yes [B6] | Yes, from 3.11 [K2] |
| PII redaction | Yes, built in: emails, card numbers, IPv4 addresses, US SSNs, and your own patterns | Yes, with a separate Presidio service [L6] | Enterprise only [P2] | Enterprise guardrails [B7] | Enterprise only, with a separate PII service [K5] |
| Dashboard | Yes, embedded in the binary | Yes, an admin UI [L7] | Yes, a log console at `/public/` [P2] | Yes, a web UI [B1] | In Konnect [K1] |
| Prometheus and OpenTelemetry | Both | Both [L8] | Not in the open-source gateway. Observability is in the hosted app [P2]. | Both [B8] | OpenTelemetry [K1]. Prometheus for AI metrics is not in the AI Gateway docs. |
| License | Apache-2.0 | MIT, except the `enterprise/` directory [L9] | MIT [P2] | Apache-2.0, with an enterprise edition [B9] | Apache-2.0 for Kong Gateway. The advanced AI plugins are Enterprise only [K6]. |

## Speed

All the numbers below come from the benchmarks of this repository, on the same machine: an Intel Core i7-12700 with Debian 13. A gateway that has no number was not measured yet. Vendor numbers from other setups are not in the table, because they are not comparable.

| | Tollgate | LiteLLM proxy | Portkey gateway | Bifrost | Kong AI Gateway |
| --- | --- | --- | --- | --- | --- |
| Added TTFT, p50 [1] | +0.52 to +0.74 ms | Not measured yet | Not measured yet | Not measured yet | Not measured yet |
| Added TTFT, p99 [1] | +1.19 to +3.31 ms | Not measured yet | Not measured yet | Not measured yet | Not measured yet |
| CPU and peak memory at 1,000 requests each second [1] | 1.27 cores, 166 MiB | Not measured yet | Not measured yet | Not measured yet | Not measured yet |
| Added latency p50, upstream with no delay [2] | 0.18 ms | 5.83 ms (1 worker) | Not measured yet | Not measured yet | Not measured yet |
| Throughput on 4 cores, upstream with no delay [2] | 53,674 req/s | 593 req/s (4 workers) | Not measured yet | Not measured yet | Not measured yet |
| Added latency p50, OpenAI, 1 KiB prompt, 1 in flight [3] | +0.195 ms | +6.361 ms (4 workers) | +0.268 ms | +0.609 ms | −0.002 ms [4] |
| Added latency p50, OpenAI, 100 KiB prompt, 1 in flight [3] | +1.567 ms | +6.603 ms (4 workers) | +0.615 ms | +0.926 ms | +0.837 ms |
| Throughput on 4 cores, OpenAI, 1 KiB prompt, 64 in flight [3] | 64,325 req/s | 520 req/s (4 workers) | 4,640 req/s | 18,114 req/s | 28,536 req/s |

1. The [gateway overhead benchmark](benchmark.md) of 2026-11-29: a mix of streamed and not streamed Anthropic requests, half with a 100 KiB prompt, against a fake provider that sends the first token after 300 ms. The raw results are in [`testdata/bench`](../testdata/bench).
2. The [proxy benchmark](../BENCHMARKS.md) of 2026-11-28, with Tollgate at commit `c367f67` and LiteLLM 1.109.1: small requests against a fake provider with no delay. That run is before runaway agent detection.
3. The [gateway comparison](#openai-chat-completions-with-a-local-upstream) of 2026-12-01, with Tollgate at commit `cf19ca4`. Each value is the median of five paired repeats. The section below gives all the prompt sizes and concurrency levels.
4. A negative value means that the gateway path was faster than the direct path. This value is noise. Refer to note [a] below.

The Bifrost documentation publishes its own numbers: 59 µs of added latency on an AWS t3.medium and 11 µs on a t3.xlarge, at 5,000 requests each second, on its own setup [B10]. That number is not measured with this harness.

### OpenAI chat completions with a local upstream

This benchmark sends the same OpenAI chat completions request to each gateway and to the mock upstream directly. The mock is the Tollgate fake provider (`cmd/fakeprovider`). It sends a fixed completion that is not streamed, with no delay. Each gateway is a plain pass-through to the mock, with logs, caches, databases and telemetry off where the gateway has a setting for them. The harness is in [`bench/compare`](../bench/compare).

**Method**

- Before the timed trials, the runner sent one request through each gateway. It checked that the completion was correct and that the mock received exactly one request.
- Prompts of 1 KiB and 100 KiB. 1, 8 and 64 requests in flight, on keep-alive HTTP/1.1 connections. The client reads each full response.
- Each trial has `10 s` of warmup and `30 s` of measurement. There are five repeats. In each repeat, the gateway order moves by one place.
- The runner puts a direct trial before and after each gateway trial (direct, gateway 1, direct, gateway 2, …, direct). The baseline of a gateway is the mean of its two adjacent direct trials.
- The change and the added latencies are differences inside each repeat. The table shows the median of the five differences. Thus a value in the table is not always the difference of the two median columns.
- An added percentile is the gateway percentile minus the direct percentile. It is not a percentile of the added time. Thus an added p99 can be smaller than an added p50 when the direct path has a long tail.
- 330 trials, 351,810,932 requests, 0 errors.

**Machine**

| | |
| --- | --- |
| CPU | Intel Core i7-12700: 8 performance cores with 2 threads each, and 4 efficiency cores. 20 hardware threads. |
| Memory | 32 GB |
| OS | Debian 13, Linux 6.12.107+deb13-amd64 |
| CPU pinning | Gateway: CPUs 0, 2, 4 and 6 (one thread on each of 4 performance cores). Mock: CPUs 8–13. Load generator: CPUs 14–19. |
| Tollgate | Commit `cf19ca479947fc164c5c0aa268a9b349ad8f024c`, Go 1.27.3 |

**Results**

| Prompt | In flight | Gateway | Direct req/s | Gateway req/s | Change | Added mean ms | Added p50 ms | Added p95 ms | Added p99 ms |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 KiB | 1 | Tollgate | 6,389 | 2,894 | −54.7% | +0.188 | +0.195 | +0.227 | +0.259 |
| 1 KiB | 1 | LiteLLM | 6,405 | 153 | −97.7% | +6.402 | +6.361 | +6.690 | +6.945 |
| 1 KiB | 1 | Portkey | 6,475 | 2,287 | −64.4% | +0.280 | +0.268 | +0.276 | +0.358 |
| 1 KiB | 1 | Bifrost | 6,497 | 1,343 | −79.3% | +0.594 | +0.609 | +0.814 | +0.887 |
| 1 KiB | 1 | Kong AI Gateway | 6,344 | 5,581 | −13.6% | +0.025 | −0.002 [a] | +0.143 | +0.210 |
| 1 KiB | 8 | Tollgate | 139,476 | 59,359 | −57.4% | +0.077 | +0.072 | +0.116 | +0.139 |
| 1 KiB | 8 | LiteLLM | 137,949 | 489 | −99.7% | +16.288 | +16.056 | +24.006 | +27.475 |
| 1 KiB | 8 | Portkey | 142,509 | 3,431 | −97.6% | +2.273 | +2.174 | +2.429 | +5.701 |
| 1 KiB | 8 | Bifrost | 142,358 | 20,480 | −85.6% | +0.334 | +0.287 | +0.629 | +0.856 |
| 1 KiB | 8 | Kong AI Gateway | 139,870 | 24,113 | −82.8% | +0.274 | +0.240 | +0.531 | +1.193 |
| 1 KiB | 64 | Tollgate | 159,589 | 64,325 | −59.6% | +0.592 | +0.618 | +0.745 | +2.289 |
| 1 KiB | 64 | LiteLLM | 161,237 | 520 | −99.7% | +122.235 | +121.295 | +130.680 | +136.678 |
| 1 KiB | 64 | Portkey | 174,616 | 4,640 | −97.4% | +13.422 | +12.465 | +16.644 | +18.845 |
| 1 KiB | 64 | Bifrost | 173,072 | 18,114 | −89.5% | +3.162 | +2.747 | +6.766 | +11.946 |
| 1 KiB | 64 | Kong AI Gateway | 161,716 | 28,536 | −82.4% | +1.851 | +1.732 | +2.824 | +7.268 |
| 100 KiB | 1 | Tollgate | 1,679 | 467 | −72.4% | +1.555 | +1.567 | +1.637 | +1.656 |
| 100 KiB | 1 | LiteLLM | 1,680 | 139 | −91.7% | +6.601 | +6.603 | +6.472 | +6.535 |
| 100 KiB | 1 | Portkey | 1,725 | 790 | −54.2% | +0.687 | +0.615 | +0.558 | +1.602 |
| 100 KiB | 1 | Bifrost | 1,737 | 600 | −65.7% | +1.092 | +0.926 | +1.811 | +4.833 |
| 100 KiB | 1 | Kong AI Gateway | 1,700 | 216 | −87.4% | +4.039 | +0.837 | +43.318 | +46.099 |
| 100 KiB | 8 | Tollgate | 11,227 | 8,850 | −21.7% | +0.196 | +0.174 | +0.133 | +0.283 |
| 100 KiB | 8 | LiteLLM | 11,355 | 443 | −96.1% | +17.324 | +16.836 | +26.500 | +30.169 |
| 100 KiB | 8 | Portkey | 11,431 | 1,072 | −90.6% | +6.753 | +6.397 | +9.930 | +10.571 |
| 100 KiB | 8 | Bifrost | 11,383 | 3,877 | −65.8% | +1.358 | +0.975 | +3.252 | +6.163 |
| 100 KiB | 8 | Kong AI Gateway | 11,169 | 820 | −92.8% | +9.036 | +0.524 | +45.431 | +47.840 |
| 100 KiB | 64 | Tollgate | 20,933 | 8,701 | −58.6% | +4.309 | +5.861 | +3.516 | +2.242 |
| 100 KiB | 64 | LiteLLM | 20,343 | 497 | −97.6% | +125.146 | +127.219 | +127.475 | +133.557 |
| 100 KiB | 64 | Portkey | 20,611 | 1,072 | −94.8% | +56.475 | +58.752 | +59.980 | +59.896 |
| 100 KiB | 64 | Bifrost | 20,673 | 3,840 | −81.4% | +13.572 | +13.717 | +27.926 | +36.481 |
| 100 KiB | 64 | Kong AI Gateway | 20,981 | 2,413 | −88.5% | +23.436 | +42.554 | +37.122 | +35.002 |

**Notes**

- **[a]** Kong at 1 KiB and 1 in flight has an added p50 of −0.002 ms. This is the measured value. The five repeats go from −0.003 to +0.027 ms. This value is noise. The added mean is +0.025 ms, and the added p95 is +0.143 ms. At 1 in flight, the direct p50 is about 0.16 ms. At 8 in flight, it is 0.048 ms. Thus most of the direct latency at 1 in flight is the time to wake idle CPUs, not work. The CPUs have the C6, C8 and C10 idle states. An extra hop can keep a CPU awake and decrease the wake time of the next hop. This can cancel the small cost of the Kong hop at the median. We did not measure this effect directly. An earlier partial run, which we did not keep, also showed a small negative added p50 for Tollgate at 1 in flight. In this run, the added p50 of Tollgate is +0.195 ms.
- **Direct ceiling.** At 1 KiB with 8 and 64 in flight, the direct path gets 132,000 to 186,000 req/s. There, the mock and the load generator set the limit, not a gateway. The load generator used up to 4.5 of its 6 CPUs. Thus the change in throughput in these rows compares the gateway with the limit of the mock and the load generator. All the gateways stayed far below that limit. In the gateway trials, the load generator used at most 2.4 CPUs, so it did not limit the gateways.
- **Kong with 100 KiB prompts.** Many requests through Kong take 40 to 50 ms. At 1 in flight, the p50 is 1.3 to 1.8 ms and the p95 is 44 to 45 ms. At 64 in flight, the p50 is about 43 ms. A delay of 40 ms is typical of a TCP delayed acknowledgment. We did not find the cause and we did not tune Kong for it. The values are as measured.
- **LiteLLM** used 4 workers, one for each gateway CPU. With fewer workers, its throughput is lower.
- **Portkey.** The open-source Node.js server has built-in live-log middleware. This middleware reads and processes each `/v1/` response for the log console, also when the console has no connection. We found no setting that disables it. Thus the Portkey numbers include this work.
- **Not measured here:** streamed responses, the Anthropic Messages API, CPU and memory use of each gateway, and the hosted options (Portkey Cloud, Konnect). The enterprise features of each gateway were off or not installed.

**Versions and configuration**

| Gateway | Version | Configuration ([`bench/compare/config`](../bench/compare/config)) |
| --- | --- | --- |
| Tollgate | Commit `cf19ca4`, built from source | One OpenAI target, one tenant key, usage sink `none`, runaway detection off. Output to `/dev/null`. |
| LiteLLM proxy | `litellm[proxy]` 1.111.1 on Python 3.13.5, in a uv virtual environment | 4 workers. No database. No callbacks. Spend logs, spend updates, message logging and cache off. Log level `ERROR`. |
| Portkey gateway | `@portkey-ai/gateway` 1.15.2 on Node.js 24.22.1 | Headless (`--headless`). Mock host is trusted. Log level `error`. No cache and no logging plugin. |
| Bifrost | `maximhq/bifrost:v2.7.0-amd64`, digest `sha256:407394012e2f7fa6d12e42447fd48e4586b566dcb19680ac8a34764215ce3314` | Host network. Telemetry plugin, governance plugin, logs store, content logging and database off. No cache. Docker log driver `none`. |
| Kong AI Gateway | `kong/kong-gateway:3.16.0.4-debian`, digest `sha256:b4e2cea42e82f6fec6ca8a464d54c338eba14f01edd518dac803f11c910b8c36` | Host network. DB-less, 4 worker processes, no license. One route with the `ai-proxy` plugin (`llm/v1/chat`, OpenAI). Access log, payload logging and statistics off. Docker log driver `none`. |

Docker 26.1.5 ran the two containers.

**Reproduce**

Goal: run the full matrix again and get new result files.

Prerequisites:

- A Linux machine with at least 20 hardware threads. The runner pins processes to CPUs 0 to 19.
- Go, Python 3, Docker and the `taskset` command.
- The LiteLLM proxy 1.111.1 in a virtual environment at `~/src/tmp/tollgate-competitor-bench/litellm`.
- The Portkey gateway 1.15.2, installed with npm in `~/src/tmp/tollgate-competitor-bench/portkey`.
- The two Docker images at the versions above.
- Free loopback ports `18080`, `18081`, `18082`, `18090`, `8080` and `8787`.

Procedure:

1. Stop other heavy work on the machine.
2. In the root of the repository, run this command:

   ```sh
   bench/compare/run.sh direct tollgate litellm portkey bifrost kong
   ```

3. Wait until the command stops. A full run takes about `3.7 h`.

Result: the script builds Tollgate, the mock and the load generator, and then runs the full matrix. It writes the results to `bench/compare/results/<date>/`. The [raw results](../bench/compare/results/2026-12-01/direct-tollgate-litellm-portkey-bifrost-kong.jsonl) have one JSON line for each trial. The [summary](../bench/compare/results/2026-12-01/direct-tollgate-litellm-portkey-bifrost-kong.summary.json) gives the median, minimum and maximum of each paired value. The [machine file](../bench/compare/results/2026-12-01/direct-tollgate-litellm-portkey-bifrost-kong.machine.json) gives the commit and the CPU pinning.

If the run fails:

- If the runner reports that a loopback port is in use, stop the process on that port. Then run the command again.
- If a gateway does not return the expected completion, or does not send exactly one request to the mock, examine the configuration of that gateway in `bench/compare/config`. Then run the command again.
- If the run stops before the end, stop the `tollgate-compare-*` containers with `docker stop`. An incomplete run has no `.summary.json` file. Delete its `.jsonl` and `.machine.json` files. Then run the command again.

The archived comparison records [how to configure the other gateways](https://github.com/ykakade/tollgate/blob/cf548f8da554840e073dc20e4494484d58619509/docs/comparison.md#measure-the-other-gateways).

## Sources

Tollgate: [README features](../README.md#features), [agent features](agent-features.md), [reliability](reliability.md), [observability](observability.md), [LICENSE](../LICENSE).

LiteLLM, from the clone at commit `709b27e268`:

- **L1:** `README.md`, lines 7, 15 and 46. It covers the self-hosted proxy, the hosted proxy link, and "100+ LLM providers".
- **L2:** `litellm/proxy/hooks/max_budget_per_session_limiter.py`, the module docstring.
- **L3:** `litellm/litellm_core_utils/streaming_handler.py`, `_handle_stream_fallback_error` and `MidStreamFallbackError`.
- **L4:** `litellm/router_utils/pre_call_checks/prompt_caching_deployment_check.py` and `deployment_affinity_check.py`, the module docstrings.
- **L5:** `litellm/proxy/anthropic_endpoints/` and `litellm/proxy/response_api_endpoints/`.
- **L6:** `litellm/proxy/guardrails/guardrail_hooks/presidio.py`, with `presidio_analyzer_api_base`.
- **L7:** `ui/litellm-dashboard/`.
- **L8:** `litellm/integrations/prometheus.py` and `litellm/integrations/opentelemetry.py`. A comment in `prometheus.py` refers to "non-premium users", so some Prometheus options can need a LiteLLM Enterprise license.
- **L9:** `LICENSE`.

Bifrost, from the clone at commit `edc4f8d3c`:

- **B1:** `docs/quickstart/gateway/setting-up.mdx`. It covers the NPX binary, Docker, and the dashboard.
- **B2:** `README.md`, line 15: "23+ providers".
- **B3:** `docs/features/governance/budget-and-limits.mdx`, the example at lines 108 to 120.
- **B4:** `docs/features/retries-and-fallbacks.mdx`.
- **B5:** `docs/integrations/what-is-an-integration.mdx`: "Bifrost converts the request/response format of the provider API to the Bifrost API format".
- **B6:** `transports/bifrost-http/handlers/inference.go`, the `/v1/responses` route, and `docs/openapi/paths/integrations/openai/responses.yaml`.
- **B7:** `docs/enterprise/guardrails/redaction.mdx`.
- **B8:** `docs/features/observability/prometheus.mdx` and `docs/features/observability/otel.mdx`.
- **B9:** `LICENSE` and `docs/enterprise/`.
- **B10:** `docs/benchmarking/getting-started.mdx`, the table "Performance Comparison at a Glance".

Portkey, from the official repository and documentation:

- **P1:** <https://github.com/Portkey-AI/gateway/blob/main/docs/installation-deployments.md>, "Local Deployment".
- **P2:** <https://github.com/Portkey-AI/gateway>, README and repository license. It covers the providers, Portkey Cloud, the Gateway Console, the enterprise list with PII redaction, and the features of the hosted app.
- **P3:** <https://portkey.ai/docs/product/ai-gateway/virtual-keys/budget-limits>.
- **P4:** <https://portkey.ai/docs/product/ai-gateway/fallbacks> and the README "Reliable Routing" section.
- **P5:** <https://portkey.ai/docs/product/ai-gateway/load-balancing>, "Sticky Load Balancing".
- **P6:** <https://portkey.ai/docs/product/ai-gateway/universal-api>, "Three API Formats, Any Provider".
- **P7:** <https://portkey.ai/docs/product/ai-gateway/custom-hosts>.

Kong, from the official documentation:

- **K1:** <https://developer.konghq.com/ai-gateway/>.
- **K2:** <https://developer.konghq.com/plugins/ai-proxy/>.
- **K3:** <https://developer.konghq.com/plugins/ai-rate-limiting-advanced/>.
- **K4:** <https://developer.konghq.com/plugins/ai-proxy-advanced/>.
- **K5:** <https://developer.konghq.com/plugins/ai-sanitizer/>.
- **K6:** <https://github.com/Kong/kong>, LICENSE, and the Enterprise notices on the plugin pages.

Helicone is not in the comparison, because its sources were not checked.
