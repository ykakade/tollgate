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

1. The [gateway overhead benchmark](benchmark.md) of 2026-11-29: a mix of streamed and not streamed Anthropic requests, half with a 100 KiB prompt, against a fake provider that sends the first token after 300 ms. The raw results are in [`testdata/bench`](../testdata/bench).
2. The [proxy benchmark](../BENCHMARKS.md) of 2026-11-28, with Tollgate at commit `c367f67` and LiteLLM 1.109.1: small requests against a fake provider with no delay. That run is before runaway agent detection.

The Bifrost documentation publishes its own numbers: 59 µs of added latency on an AWS t3.medium and 11 µs on a t3.xlarge, at 5,000 requests each second, on its own setup [B10]. That number is not measured with this harness.

### Measure the other gateways

The commands below use the `BENCH_TARGET` option of `make bench`. Each run writes `bench/.work/results-<name>/report.md` and a chart. See [benchmark another gateway](benchmark.md#benchmark-another-gateway) for all the options. These gateways were not installed or run for this page.

**LiteLLM.** Install LiteLLM in a virtual environment, for example with `uv venv` and `uv pip install 'litellm[proxy]'`. Use the `litellm.yaml` of [benchmark.md](benchmark.md#litellm), then run:

```sh
LITELLM_MODE=PRODUCTION LITELLM_LOG=ERROR LITELLM_LOCAL_MODEL_COST_MAP=True \
  litellm --config litellm.yaml --host 127.0.0.1 --port 4000 &
BENCH_TARGET=http://127.0.0.1:4000 BENCH_TARGET_NAME=litellm \
  BENCH_TARGET_KEY=sk-bench BENCH_TARGET_PID=$! make bench
```

**Bifrost.** The local clone did not build from the Go module cache. These modules were not in the cache: `go.uber.org/automaxprocs`, `github.com/fasthttp/router`, `github.com/pion/webrtc/v4`, `github.com/pion/rtcp`, `github.com/ProtonMail/go-crypto`, `github.com/kevinburke/ssh_config` and `github.com/skeema/knownhosts`. The build also needs the web UI, which needs npm. With network access, run `make build` in the Bifrost clone, or use `npx -y @maximhq/bifrost`. Then give Bifrost this `config.json` in its app directory, so that the `anthropic` provider uses the fake provider:

```json
{
  "providers": {
    "anthropic": {
      "keys": [{"name": "fake", "value": "mock", "models": ["*"], "weight": 1.0}],
      "network_config": {"base_url": "http://127.0.0.1:18090"}
    }
  }
}
```

```sh
npx -y @maximhq/bifrost -app-dir ./bifrost-bench &
BENCH_TARGET=http://127.0.0.1:8080/anthropic BENCH_TARGET_NAME=bifrost make bench
```

The load generator adds `/v1/messages` to the base URL, so the requests go to the Anthropic route of Bifrost. This configuration is not tested. If Bifrost needs the model as `anthropic/claude-sonnet-5-5`, set `BENCH_MODEL=anthropic/claude-sonnet-5-5`. `BENCH_MODEL` also changes the model name of the direct run, and the fake provider accepts any model name.

**Portkey.** See [Portkey and other gateways](benchmark.md#portkey-and-other-gateways). The open-source gateway blocks custom hosts on `localhost` and private addresses by default [P7], so it can refuse the fake provider at `127.0.0.1`.

**Kong.** The advanced AI plugins need an Enterprise license. Configure the `ai-proxy` plugin with `llm_format: anthropic` and the fake provider as the upstream, then set `BENCH_TARGET` to the Kong route.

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
