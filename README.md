<a href="https://github.com/ykakade/tollgate">
  <img src="docs/assets/readme-banner.webp" width="100%" alt="Tollgate, the AI gateway for coding agents: hard budgets per session, failover before the first byte, and a price on every request.">
</a>

<h3 align="center">Put your coding agents on a budget.</h3>

<p align="center">
  Tollgate is a self-hosted gateway for Claude Code and any agent that uses the Anthropic or OpenAI API.<br>
  It refuses requests that would go over a budget, fails over when a provider goes down, and prices every request.<br>
  <strong>Two environment variables. No code changes. One Go binary.</strong>
</p>

<p align="center">
  <a href="https://github.com/ykakade/tollgate/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/ykakade/tollgate/ci.yml?branch=main&label=CI" alt="CI status"></a>
  <a href="https://github.com/ykakade/tollgate/releases/latest"><img src="https://img.shields.io/github/v/release/ykakade/tollgate?color=2a78d6" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/ykakade/tollgate?color=2a78d6" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-2a78d6" alt="Apache-2.0 license"></a>
  <a href="https://ykakade.github.io/tollgate/"><img src="https://img.shields.io/badge/docs-ykakade.github.io%2Ftollgate-2a78d6" alt="Documentation site"></a>
</p>

<p align="center">
  <a href="#quick-start"><strong>Quick start</strong></a> ·
  <a href="#how-it-works"><strong>How it works</strong></a> ·
  <a href="#see-it-work"><strong>See it work</strong></a> ·
  <a href="#features"><strong>Features</strong></a> ·
  <a href="https://ykakade.github.io/tollgate/"><strong>Documentation</strong></a> ·
  <a href="#faq"><strong>FAQ</strong></a>
</p>

## Why Tollgate

Coding agents do not spend money like chat apps. One task can send hundreds of large requests and run for an hour while nobody watches the meter. One bad minute at the provider can stop the task.

| Without Tollgate | With Tollgate |
| --- | --- |
| An agent stuck in a loop spends the month's budget overnight. | Each session and each month has a hard budget. Tollgate reserves the estimated cost **before** it sends a request, and refuses with HTTP 402 when the money is gone. If the agent repeats the same failed tool use, Tollgate stops it earlier, with HTTP 422. |
| The provider returns `529 Overloaded`, and an hour-long task stops. | Tollgate fails over to the next target, such as a second account or Claude on Vertex AI, **before the first byte** reaches the agent. The agent gets a normal response. |
| The invoice goes up, and nobody knows which task spent the money. | Tollgate prices every request and tags it with its tenant, key, and session. The dashboard and `tollgate report` show where the money went. |
| Ten agents share one provider key, with no limits. | Each person or agent gets its own Tollgate key, with its own models, rate limits, and budget. The provider key stays on the gateway. |

## Quick start

### Try it with no API key

Prerequisites: the Go version in [`go.mod`](go.mod). No API key, Node.js, or Docker.

```sh
go install github.com/ykakade/tollgate/cmd/tollgate@latest
tollgate demo
```

Open `http://127.0.0.1:9090`. Tollgate runs with in-process fake providers, 7 days of synthetic history, and live agent-like sessions. One fake provider always fails, so you can watch failover and circuit breakers at work. The demo prints a `curl` command with a demo key, so you can send your own request. Stop the demo with `Ctrl-C`.

### Put Claude Code behind Tollgate

1. Install Tollgate:

   ```sh
   go install github.com/ykakade/tollgate/cmd/tollgate@latest
   ```

2. Download the Claude Code example configuration, and make a key:

   ```sh
   curl -fsSLO https://raw.githubusercontent.com/ykakade/tollgate/main/examples/claude-code/tollgate.yaml
   tollgate keys create -id laptop
   ```

   In `tollgate.yaml`, remove `[]` after `keys:` and add the two lines that the command shows. Keep the key that starts with `tg_`.

3. Start the gateway with your Anthropic API key:

   ```sh
   export ANTHROPIC_API_KEY='YOUR_ANTHROPIC_API_KEY'
   tollgate serve -config tollgate.yaml
   ```

4. In a second terminal, start Claude Code with the Tollgate address, the Tollgate key, and a session name:

   ```sh
   export ANTHROPIC_BASE_URL=http://127.0.0.1:8080
   export ANTHROPIC_AUTH_TOKEN='YOUR_TOLLGATE_KEY'
   export ANTHROPIC_CUSTOM_HEADERS='x-tollgate-session: my-task'
   claude
   ```

   To do this step with one command and see the money left in a status line, run `TOLLGATE_KEY='YOUR_TOLLGATE_KEY' tollgate claude` instead. See [the Claude Code example](examples/claude-code/README.md#show-the-budget-in-claude-code).

**Result:** Claude Code works as usual. The task `my-task` has a $5 session budget, the month has a $50 budget, and each request writes its cost to `data/usage.jsonl`. Open `http://127.0.0.1:9090` to see the spend.

<details>
<summary><strong>Other ways to install</strong></summary>

- **Homebrew (macOS):** `brew install ykakade/tap/tollgate`. See [Install with Homebrew](docs/quickstart.md#install-with-homebrew).
- **Docker:** `ghcr.io/ykakade/tollgate` for Linux on amd64 and arm64. The image is distroless, runs as a user that is not root, and has a health check on `/healthz`. See [Run with Docker](docs/quickstart.md#run-with-docker).
- **Release binaries:** Linux and macOS archives for amd64 and arm64 are on the [releases page](https://github.com/ykakade/tollgate/releases/latest). Each release has checksums, a keyless cosign signature, and GitHub build provenance. The [installation guide](docs/quickstart.md#install-a-release-binary) shows how to verify them.
- **From source:** clone the repository and run `make build`. The binaries are in `bin/`.
- **Full demo stack:** with Docker Compose, `make demo` starts Tollgate with fake providers, a load generator, Prometheus, Grafana, and Jaeger. See [observability](docs/observability.md#demo-stack).

</details>

> [!NOTE]
> Tollgate is alpha software (v0.1.1). The configuration format can change before v1.0. Read the [budget tolerances](docs/limits.md#worst-case-overspend) before you depend on a budget.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme-flow-dark.webp">
  <img alt="Agents such as Claude Code and the Anthropic and OpenAI SDKs send requests to Tollgate. Tollgate authenticates the key, runs a preflight, checks limits and budgets, checks the response cache, forwards the request with fallbacks, and settles the cost. It sends requests to Anthropic, Vertex AI, OpenAI, or Ollama, and writes to the dashboard, a JSONL usage file, Prometheus, and OpenTelemetry." src="docs/assets/readme-flow-light.webp" width="100%">
</picture>

Clients keep their native API and change only the base URL and the key. For each request, Tollgate:

1. **Authenticates** the Tollgate key and finds its tenant, models, and limits.
2. **Estimates** the input tokens and reads `max_tokens` from the request.
3. **Reserves** the rate limit and the estimated cost. If the tenant is over a limit, the request stops here with 429 or 402.
4. **Checks** the opt-in response cache. A hit costs no provider tokens.
5. **Forwards** the request to the first healthy target. If that target fails before the first response byte, Tollgate tries the next one.
6. **Settles** the real cost from the reported usage, and writes one usage event.

Streams pass through byte for byte, unless redaction or a budget cutoff changes them. One process keeps its state in memory. Several copies share limits and budgets through Redis.

## See it work

<a href="https://ykakade.github.io/tollgate/#see-it-work"><img src="docs/assets/tollgate.webp" width="100%" alt="Tollgate feature tour: request controls, provider failover, circuit breakers, budgets, agent sessions, traces, and the embedded dashboard."></a>

<p align="center"><sub>The 81-second tour. <a href="https://ykakade.github.io/tollgate/#see-it-work">Watch it in 1080p</a>, or read <a href="docs/video/README.md">how it is made</a>.</sub></p>

### Real output

This is real output from a local run with two [fake providers](cmd/fakeprovider). The primary always returns 529, and the session budget is $0.01.

The primary fails, so Tollgate sends the request to the backup. The response headers tell you what happened:

```http
HTTP/1.1 200 OK
X-Tollgate-Attempts: 2
X-Tollgate-Cache: bypass
X-Tollgate-Model: claude-sonnet-5-5
X-Tollgate-Overhead-Ms: 0.068
X-Tollgate-Provider: backup
X-Tollgate-Session-Remaining-Usd: 0.007944
```

69 requests later, the session budget is spent. Tollgate refuses request 70 with `402 Payment Required`, in the error format of the caller's API, and the provider never sees it:

```json
{
  "type": "error",
  "error": {
    "type": "budget_exceeded",
    "message": "The session \"fix-flaky-test\" does not have sufficient budget for this request. The session budget is 0.01 USD, and the spend is 0.008004 USD. Start a new session, or increase the limit_usd of the session budget."
  }
}
```

The usage file has the whole story:

```console
$ tollgate report -file data/usage.jsonl -group-by session
                  SESSION  REQUESTS  FALLBACKS  SWITCHES  INPUT  CACHE READ  CACHE WRITE  OUTPUT  COST USD  CACHE LOSS USD
  personal/fix-flaky-test        70          1         0   1932           0            0     414  0.008004            0.00
```

### The dashboard

The dashboard is built into the binary. Select a tenant and a time range, then open a session to see its budget and its requests.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/dashboard-overview-dark.png">
  <img alt="Tollgate overview: spend, cache use, request totals, hourly charts, and route costs" src="docs/assets/dashboard-overview-light.png">
</picture>

<details>
<summary><strong>Show agent sessions and provider health</strong></summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/dashboard-session-dark.png">
  <img alt="Session detail with remaining budget, spend projection, and request timeline" src="docs/assets/dashboard-session-light.png">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/dashboard-providers-dark.png">
  <img alt="Provider circuit breaker states and time to first token" src="docs/assets/dashboard-providers-light.png">
</picture>

</details>

The screenshots use synthetic data from `make dashboard-demo`. See the [admin API and dashboard guide](docs/admin-api.md).

## Features

| Capability | What you get |
| --- | --- |
| **Budgets that hold** | Month and session budgets for each tenant. A hard budget reserves the estimated cost first, refuses with HTTP 402, and cuts off a stream at the limit. A soft budget only warns. |
| **Runaway agent detection** | If an agent repeats the same failed tool use, with the same input and error, Tollgate stops it with HTTP 422 before it spends the budget. A new message from a person lets it continue. |
| **Failover before the first byte** | Up to 10 ordered targets for each route, bounded retries, a retry budget, circuit breakers, and separate connect, first-token, idle, and total timeouts. |
| **Agent sessions** | Session IDs from a header or from a hash of the prompt prefix. Sticky routing keeps a session on the target with the warm prompt cache. Projections show the requests and minutes left. |
| **Traffic controls** | Requests and tokens per minute for each tenant, with `ratelimit-*` and `retry-after` headers. Several copies share the counters through Redis. |
| **Privacy** | Opt-in redaction of emails, card numbers, IP addresses, US SSNs, and your own patterns, with placeholders restored in the response. Logs and usage events hold no prompt text. |
| **Exact response cache** | Opt-in for each route, and scoped by tenant. A hit costs no provider tokens. |
| **Native APIs** | Anthropic `/v1/messages`, OpenAI `/v1/chat/completions`, and the OpenAI Responses API `/v1/responses`, with and without streaming. Targets: Anthropic, OpenAI, Claude on Vertex AI, and Ollama. |
| **Visibility** | An embedded dashboard, a JSONL usage file, `tollgate report`, Prometheus metrics, and OpenTelemetry traces with one span for each upstream attempt. |

The [agent features](docs/agent-features.md) and [reliability](docs/reliability.md) guides give the exact behavior.

## Built like infrastructure

**255 tests** · **90.5% statement coverage** · **5 fuzz targets** · **34 architecture decision records** · **signed releases**

- **Byte-exact streams.** Golden tests compare recorded provider streams byte for byte. A client disconnect cancels the upstream request, and a graceful shutdown drains open streams.
- **Real clients.** Integration tests run the official Anthropic and OpenAI SDKs against the gateway.
- **Shared state under load.** Cluster tests run three gateway copies on one real Redis. They check the rate limit tolerance and the worst-case budget overspend.
- **Measured overhead.** A [reproducible benchmark](BENCHMARKS.md) compares Tollgate with the LiteLLM proxy on a mock upstream, with no API spend. It gives the added latency, the throughput, the CPU time, and the memory.
- **Fuzzing.** Fuzz targets cover the SSE parser, request preflight, configuration loading, redaction, and runaway agent detection.
- **Decisions on record.** [36 ADRs](docs/adr/README.md) explain the store, retries, budgets, sessions, runaway agents, model downgrades, the Responses API, cache, and dashboard, with the alternatives that were rejected.
- **Supply chain.** CI runs the race detector, static analysis, `govulncheck`, a link check, and a demo-stack check. Releases have checksums, a keyless cosign signature, and build provenance. The Docker image has a cosign signature, an SBOM, and build provenance.

<details>
<summary><strong>Measured: sticky routing cost 25% less in a simulated 6-minute outage</strong></summary>

<br>

<img src="docs/assets/sticky-replay.svg" width="720" alt="Bar chart: one 40-request agent session costs 0.260 USD with or without sticky routing when there is no outage, 0.294 versus 0.309 USD in a 100-second outage, and 0.294 versus 0.390 USD in a 6-minute outage.">

A synthetic agent session sends 40 growing requests through two fake providers with a simulated 5-minute prompt cache. Without an outage, sticky routing changes nothing. During a long outage, it stops the session from moving back to the recovered primary with a cold cache. Run `make replay` to reproduce the numbers, and read the [replay results](docs/agent-features.md#replay-results) for the method and its limits.

</details>

## FAQ

<details>
<summary><strong>How is Tollgate different from LiteLLM or Portkey?</strong></summary>

<br>

Those are general-purpose LLM gateways with many more providers and features. Tollgate does less, on purpose. It is built for coding agents: budgets for each agent session, sticky routing that keeps the prompt cache warm, streams that pass through byte for byte, and one static binary with no database. If you need dozens of providers or a hosted service, one of those is a better fit.

</details>

<details>
<summary><strong>How much latency does Tollgate add?</strong></summary>

<br>

In the [benchmark](BENCHMARKS.md) with a local mock upstream, Tollgate added 0.18 ms to the median request, and the LiteLLM proxy added 5.8 ms. On 4 CPU cores, Tollgate completed 53,674 requests each second, and LiteLLM with 4 workers completed 593. Tollgate used 23 MiB of memory at idle. Run `make bench` to get the numbers for your machine.

To measure your own traffic, read the `x-tollgate-overhead-ms` header of each response, or `overhead_us` in each log line. It is the time that Tollgate spends before it sends the first upstream request. See [observability](docs/observability.md).

</details>

<details>
<summary><strong>Does Tollgate store my prompts?</strong></summary>

<br>

No. Logs and usage events hold IDs, token counts, timings, and costs, not prompt text. A derived session ID is a SHA-256 hash. The opt-in response cache keeps responses in memory only. Opt-in redaction can mask personal data before a request leaves the gateway.

</details>

<details>
<summary><strong>Which clients and providers work?</strong></summary>

<br>

Any client that sends the Anthropic Messages API, the OpenAI Chat Completions API, or the OpenAI Responses API and lets you set the base URL. Claude Code, Codex CLI, and the official Anthropic and OpenAI SDKs are tested. See the [Codex CLI example](examples/codex-cli/README.md).

Anthropic routes send to Anthropic or Claude on Vertex AI. OpenAI routes send to OpenAI or Ollama. Tollgate does not translate between the two formats. See [configuration](docs/configuration.md).

</details>

<details>
<summary><strong>Can I run more than one copy?</strong></summary>

<br>

Yes. Set `store.kind: redis`, and all copies share their rate limits and budgets. One Lua script checks and reserves all the limits of a request in one Redis round trip. If Redis fails, tenants with a hard budget get status 503, and other tenants continue on local rate limits. See [limits and budgets](docs/limits.md#when-the-limit-store-fails).

</details>

<details>
<summary><strong>How exact are the budgets?</strong></summary>

<br>

Tollgate reserves the estimated cost before it sends a request, then settles at the real cost. A budget can still go over its limit by a bounded amount, because a response can be longer than its reservation. The [limits guide](docs/limits.md#worst-case-overspend) gives the formula, and a cluster test checks it. To make the bound smaller, set `reservation.output_tokens` to the `max_tokens` of your clients.

</details>

## Documentation

The [documentation site](https://ykakade.github.io/tollgate/) has search and dark mode. The same guides are in [`docs/`](docs/README.md).

| Guide | Covers |
| --- | --- |
| [Quick start](docs/quickstart.md) | Installation, a first request, Claude Code, and the demos |
| [Codex CLI example](examples/codex-cli/README.md) | Codex CLI through Tollgate with month and session budgets |
| [Configuration](docs/configuration.md) | Providers, routes, tenants, keys, and every YAML field |
| [Limits and budgets](docs/limits.md) | Reservations, Redis behavior, and overspend bounds |
| [Reliability](docs/reliability.md) | Fallback rules, retries, circuit breakers, and timeouts |
| [Agent features](docs/agent-features.md) | Sessions, runaway agent detection, sticky routing, caching, redaction, and reports |
| [Admin API](docs/admin-api.md) | Dashboard access, endpoints, authentication, and data limits |
| [Observability](docs/observability.md) | Prometheus, OpenTelemetry, Grafana, and the Docker demo |
| [Operations](docs/operations.md) | Health checks, logs, shutdown, and deployment |
| [Benchmarks](BENCHMARKS.md) | Proxy overhead, throughput, and memory, compared with LiteLLM |

## Contributing

Tollgate is a young project, and early feedback shapes it.

- Found a bug, or want a feature? [Open an issue](https://github.com/ykakade/tollgate/issues).
- Want to send a change? Read [CONTRIBUTING.md](CONTRIBUTING.md). `make check` runs the same checks as CI.
- Found a security issue? Use [private vulnerability reporting](https://github.com/ykakade/tollgate/security/advisories/new). See [SECURITY.md](SECURITY.md).

<p align="center">
  <strong>If Tollgate saves you from one surprise bill, <a href="https://github.com/ykakade/tollgate">give it a star</a>.</strong><br>
  <sub>Stars help other people find the project.</sub>
</p>

<p align="center"><sub>Licensed under <a href="LICENSE">Apache-2.0</a>.</sub></p>
