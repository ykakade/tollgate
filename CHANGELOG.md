# Changelog

All important changes to Tollgate are in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- The admin usage index reads events without a copy and without a long write lock. The index is a deque of blocks of 256 immutable events, and a query takes the lock only to copy the block pointers, the head offset and the size. Usage, session and key endpoints copy no events, and a session timeline copies at most 500 events. A request that emits a usage event does not wait for a dashboard scan, and a query skips blocks outside its time range. See ADR 0032.
- `tollgate report` reads the usage file in one pass and adds each event to its group and to the total. It does not keep the events. The memory grows with the number of groups and with two `int64` values for each event with a TTFT value, for exact percentiles.

## [0.2.0] - 2026-12-04

### Added

- Budgets for each key. Each entry in the `keys` list of a tenant can have its own `budgets`, with the same windows, modes, reservation and settle step as the tenant budgets, in the same store. A request must fit in the budgets of the key and of the tenant. The 402 message names the budget that refused the request, and `denied_by` is `key_budget_month` or `key_budget_session` for a key budget. A configuration without key budgets works as before. See [key budgets](docs/limits.md#key-budgets) and ADR 0037.
- Spend alerts for each tenant and each key. `alerts.at_ratios` sets the parts of a budget limit, for example `[0.5, 0.8, 1]`. When the spend first reaches one in a window, Tollgate writes a `budget alert` warning, counts it in `tollgate_budget_alerts_total`, and, with `alerts.webhook`, sends a POST with a small JSON body and an HMAC-SHA256 signature in `x-tollgate-signature`. The webhook requests go in the background, with a 5-second timeout, at most 3 attempts and a bounded queue, so they never slow or fail a request. With Redis, each alert fires one time for all copies. See [spend alerts](docs/limits.md#spend-alerts).
- The `tollgate_budget_spend_micro_usd` and `tollgate_budget_limit_micro_usd` gauges for each month budget of a tenant or a key, and the `tollgate_alert_webhooks_total` counter.
- The `Claim` call of the limit store, with `SET NX` in Redis, and the `claim` operation of `tollgate_store_errors_total`.
- Key budgets in the `budgets` list of each key in `/admin/v1/keys`.
- An opt-in model downgrade for each tenant. When the spend of a budget reaches `downgrade.at_ratio` of its limit, or a hard budget has no money for the requested model, Tollgate sends the request to the cheaper route model in `downgrade.models` instead of status 402. The response has the `x-tollgate-downgraded-to` header. The access log, the usage event and the span have `downgraded_to`, Tollgate writes a `budget downgrade` warning, and `tollgate_budget_downgrades_total` counts the requests. See [ADR 0035](docs/adr/0035-budget-downgrade.md).
- Runaway agent detection. If the same failed tool use, with the same input and result, is in 5 of the last 10 tool turns of the conversation, Tollgate refuses the request with status 422 and the error type `runaway_detected`. The refused request reserves no money. A changed request, for example a new message from a person, can continue. The `runaway` configuration fields set the mode (`hard`, `soft` or `off`) and the limits. See [agent features](docs/agent-features.md#runaway-agent-detection) and ADR 0034.
- The `runaway` kind of `tollgate_limit_rejections_total`, the `runaway` value of `denied_by` in the access log, and the `FuzzScan` fuzz target.
- Support for the OpenAI Responses API at `POST /v1/responses`, with and without streaming, so that Codex CLI can use Tollgate. An `openai` route serves both `/v1/chat/completions` and `/v1/responses`. Responses requests have usage meters, budget reservations with `max_output_tokens`, stream budget cutoffs, `response.failed` error events, usage events, metrics, traces, redaction, and session IDs from `prompt_cache_key`. See ADR 0036.
- OpenAI prices for `gpt-5.5`, `gpt-5.4`, `gpt-5.4-mini` and `gpt-5.3-codex` in `pricing.yaml`.
- The Codex CLI example in `examples/codex-cli`, with a Tollgate configuration and a Codex CLI `config.toml`.
- Responses API replies in the fake provider, golden streams for the Responses API, and OpenAI SDK tests for the Responses API through Tollgate.
- The `tollgate claude` command. It starts Claude Code with its requests sent through Tollgate, a new session ID for the session budget, and a status line with the money left in the session and month budgets. It reads the Tollgate key from `TOLLGATE_KEY`, and removes the variables that send requests around Tollgate.
- The `tollgate statusline` command for the Claude Code `statusLine` setting. It reads the budgets from the admin API. It also works when you start Claude Code yourself.
- Release archives for macOS on amd64 and arm64, with the same checksums, signature and build provenance as the Linux archives.
- Release archives for Windows on amd64 and arm64, as zip files, with the same checksums, signature and build provenance. The quick start tells you how to install and verify them in PowerShell, and how to verify the provenance of a Homebrew install.
- A Homebrew cask in `Casks/tollgate.rb` of this repository, which is also the tap. For each release that is not a prerelease, GoReleaser commits the cask to `main` with the `GITHUB_TOKEN` of the release workflow. No secret is necessary. Install it with `brew tap ykakade/tollgate https://github.com/ykakade/tollgate` and `brew install ykakade/tollgate/tollgate`. The release guide `docs/releasing.md` tells how the release publishes the cask.
- A Docker image `ghcr.io/ykakade/tollgate` for Linux on amd64 and arm64, built by the release workflow from the new multi-stage `Dockerfile`. It is distroless, runs as the user 65532, and has a `HEALTHCHECK` on `/healthz`. Each image has a keyless cosign signature, an SBOM and a GitHub build provenance attestation.
- The `tollgate healthcheck` command. It sends a request to `/healthz` of a running gateway, for images that have no shell and no `curl`.
- The `make image` and `make image-check` targets, and a CI job that builds the image and checks its health check.
- A reproducible proxy benchmark that compares Tollgate with the LiteLLM proxy on a local mock upstream, with no API spend. It measures the added latency, the throughput, the CPU time and the memory. The [archived harness](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench) includes the `bench-litellm` target. The method, the machine and the results are in `BENCHMARKS.md`.
- A gateway overhead benchmark. It sends the same mix of streamed and not streamed Anthropic requests, with small and 100 KiB prompts, direct to the fake provider and through Tollgate. The fake provider waits 300 ms before the first token, so the upstream is the same in each run. It measures the added latency and time to first token at p50, p90 and p99, the throughput, the error rate, and the CPU and memory of the gateway. The [archived harness](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/bench) includes the `bench` target and the `BENCH_TARGET` option for other gateways. The method and the results are in `docs/benchmark.md`, and the chart is `docs/assets/bench.svg`.
- The `loadgen` flags `-mix`, `-rate` and `-header`, and the `loadgen chart` command.
- A comparison of Tollgate with the LiteLLM proxy, the Portkey gateway, Bifrost and Kong AI Gateway, with a source for each claim and the measured speed numbers, in `docs/comparison.md` and the README.
- A gateway comparison benchmark in `bench/compare`. It sends OpenAI chat completions with 1 KiB and 100 KiB prompts to the fake provider, through Tollgate, the LiteLLM proxy, the Portkey gateway, Bifrost and Kong AI Gateway. The benchmark puts a direct trial before and after each gateway trial. Run `bench/compare/run.sh` to run it. The raw results of 2026-12-01 are in `bench/compare/results/2026-12-01`.
- The measured throughput and added latency of the five gateways in `docs/comparison.md`, with the machine, the versions and the image digests.
- The `overhead` and `proxy` suites of `bench/compare/run.sh`. They repeat the archived Anthropic benchmarks for the LiteLLM proxy, the Portkey gateway, Bifrost and Kong AI Gateway, and they measure Tollgate again in the same run. The `tollgate-quickstart` target uses the configuration of the archived benchmarks. The load generator counts late starts in the `saturated` field. The raw results of 2026-12-02 are in `bench/compare/results/2026-12-02`.
- The added TTFT, the CPU and memory at 1,000 requests each second, and the added latency with an upstream that has no delay, for the other gateways, in the README and in `docs/comparison.md`. LiteLLM did not sustain 1,000 requests each second. Portkey 1.15.2 returns HTTP 500 for streamed Anthropic Messages requests, so its TTFT and CPU values are not measurable.

### Changed

- Runaway agent detection is on by default in the `hard` mode. To keep the previous behavior, set `runaway.mode: off`.
- The 402 message of a tenant session budget names the tenant: `The session budget of the tenant "team" is ...`.
- A build without version control data, such as the Docker image, can set the version and the commit of `tollgate version` with `-ldflags -X`. The values that the Go toolchain records still take precedence.
- A README for teams that evaluate Tollgate for production: install options, a production configuration example, a Mermaid architecture diagram, supported APIs and providers, observability, security, deployment notes, known limits, and the versioning policy. The README no longer has the sample budget output, the sticky routing replay chart, or the FAQ. The guides and the new README sections have the same information.

### Removed

- The benchmark harness and the Remotion launch video. The benchmark reports and their published measurements remain available.

### Fixed

- The Claude Code example did not set `reservation.output_tokens`. Each request reserved only 4,096 output tokens, but Claude Code sends `max_tokens: 32000`. One large response could then go over a hard budget. The example now reserves 32,000 output tokens, and the starter configuration describes the setting.
- The README said that each key has its own models, rate limits and budget. Models and rate limits belong to the tenant. The README now says what each key has.
- Budget reservations treated every input token as uncached, so a hard session budget refused parallel agent turns with status 402 while it still had most of its money. Reservations now use the cache ratio of the session: Tollgate keeps the cache read ratio of the last request of a session in its sticky routing entry, and the next request reserves that part of its input estimate at the cache read price. In `tollgate demo`, a warm turn of a 150,000-token context reserves 0.056 USD instead of 0.341 USD. The input estimate also leaves out base64 image data: each image counts as at most 4,800 tokens. A request with a session and a budget now has a sticky routing entry also on a route with one target. `reservation.output_tokens` keeps its default of 4,096, and the Claude Code example keeps 32,000. See [limits](docs/limits.md#cache-aware-reservations) and ADR 0038.
- A stream that stopped early, for example when a person pressed Esc in Claude Code, cost its full reservation, also when the provider had reported the exact input and cache usage in `message_start`. Such a stream now costs the reported input usage and the larger of the received output and the reserved output tokens, at the output price. In `tollgate demo`, a stopped stream of a 150,000-token cached context costs 0.056 USD instead of 0.341 USD. A stopped stream without input usage still costs at least its reservation, and now also at least the output that Tollgate received. The stream meters count the output of each metered stream for this. See [limits](docs/limits.md#reserve-and-settle) and ADR 0039.
- Runaway agent detection refused OpenAI agents that made progress. Each Chat Completions tool result counted as a failure, and the masking of all digits made a changing result, such as "build 37% done" and "build 82% done", match. Tollgate now guesses the failure from the result: a reported exit code decides, and without one, common error output such as `error:`, `--- FAIL` or a traceback counts. For the OpenAI APIs, it masks only durations, times, dates, addresses and process IDs. See ADR 0040.
- Runaway agent detection did not check OpenAI Responses API requests, so it was off for Codex CLI. It now reads the `input` items of these requests: tool calls (`function_call`, `custom_tool_call` and `local_shell_call`) and their results, with the same rules as the Chat Completions API. See [agent features](docs/agent-features.md#runaway-agent-detection) and ADR 0040.

## [0.1.1] - 2026-11-23

### Added

- The `tollgate demo` command. It starts fake providers in the same process, 7 days of synthetic usage, live agent-like sessions, and the dashboard. It needs no API key, no clone, no Node.js, and no Docker. `make dashboard-demo` now runs it.
- A searchable VitePress documentation site, a quick start guide, and documentation build and deployment commands.
- A launch video at the top of the README, made with Remotion from real Tollgate output and dashboard screenshots. The [video source](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/docs/video) is in Git history.
- A README banner, a light and dark "How it works" diagram, and a GitHub social preview image. The [original renderer](https://github.com/ykakade/tollgate/tree/cf548f8da554840e073dc20e4494484d58619509/docs/video) used Remotion stills.

### Fixed

- The vulnerability scan in CI failed on Go 1.27.3 because of GO-2026-6859 in `net/http`. Tollgate now builds with Go 1.27.4.
- `make fuzz` now runs `FuzzMask` in `internal/redact`, so CI runs all 4 fuzz targets.
- The synthetic demo history used `claude-haiku-5-5` prices 10 times higher than `pricing.yaml`, and had events after the start time of the demo. The history now uses the price table in the binary and stops at the start time.

### Changed

- A shorter README with feature comparisons, a first demo, and direct links to the guides.
- A new README that starts with the problem that Tollgate solves, with a quick start for Claude Code, real failover and budget output, and a FAQ. The feature tour moved to the "See it work" section.
- An 81-second feature tour, sharp 1080p exports, and light and dark dashboard screenshots with the current logo.
- A simplified T mark shared by the dashboard, favicon, documentation, and feature video.

## [0.1.0] - 2026-10-25

### Added

- Release archives for Linux on amd64 and arm64, with checksums, a keyless cosign signature and GitHub build provenance attestations.
- The demo GIF in the README, recorded with VHS from `docs/demo/demo.tape` by `make demo-gif`.

- Derived session IDs, a warning at the session budget threshold, approximate hard-budget stream cutoffs, and spend projections.
- Sticky routing with provider cache TTLs, target switch records, cache loss estimates, and the `tollgate report` command.
- A bounded, opt-in exact response cache per route, scoped by tenant and original request bytes.
- Tenant-level personal data redaction with built-in detectors, custom regular expressions and response placeholder restoration.
- A read-only admin API with a bounded usage index, and the embedded React dashboard with overview, sessions, providers and keys pages.
- Light and dark dashboard screenshots, a synthetic sticky routing replay with published results, build and demo targets, and dashboard build checks in CI.
- The agent features and admin API guides, and decision records ADR 0027 through ADR 0033.

- Prometheus metrics on the admin port at `server.admin_listen`, with an admin token for addresses that are not loopback addresses, and Go profiles behind `server.pprof`.
- OpenTelemetry traces with the GenAI attributes: one trace for each request, with a span for each upstream attempt, sent as OTLP JSON to `telemetry.otlp_endpoint`.
- The `x-tollgate-overhead-ms` response header.
- The demo stack in `deploy/compose` with Prometheus, Grafana, Jaeger and a load generator, the Grafana dashboard in `deploy/grafana`, and the `make demo`, `make demo-check` and `make demo-down` targets.
- The `-first-token-delay` and `-token-interval` flags of the fake provider.
- The observability guide, decision records ADR 0025 and ADR 0026, and a CI job that checks the demo stack for live data.

- Ordered fallback targets, retries before the first response byte, a retry budget, and circuit breakers for each provider, model, and region.
- The `retry` and `breaker` configuration fields, 429 cooldowns from `retry-after`, and reservation at the most expensive target's estimate.
- The `vertex` provider kind for Claude with Google Application Default Credentials, and the `ollama` kind for local models.
- Fake provider failure scenarios, the M3 acceptance suite, a bounded-buffer test for slow clients, and a reliability guide.
- Malformed SSE detection, partial usage on stream failures, and decision records ADR 0021 to ADR 0024.

- Rate limits for requests and tokens per minute for each tenant, with a sliding-window counter and the `ratelimit-*` and `retry-after` headers.
- Month and session budgets for each tenant, with hard and soft modes. A hard budget refuses requests with status 402 and the error type `budget_exceeded`.
- The `limiter.Store` interface with a memory store and a Redis store. One Lua script checks and reserves all limits of a request in one Redis round trip.
- Rate limits fail open to local limits when Redis is not available. Requests of tenants with a hard budget fail closed with status 503.
- The price table `pricing.yaml`, with the Anthropic models of `tollgate init`, and the cost of each request in micro-USD. The binary has a copy of the table.
- The JSONL usage file with one usage event for each request, and the rebuild of the month and session spend from the file at start.
- The `x-tollgate-session` request header for session budgets.
- The configuration fields `store`, `usage`, `pricing`, `reservation`, `tenants[].limits` and `tenants[].budgets`.
- The rate limits and budgets guide, with the tolerance of the rate limits and the worst-case overspend of a budget, and decision records ADR 0018, ADR 0019 and ADR 0020.
- Tests with three Tollgate copies that share one limit and one budget, a restart test with the real binary, and SDK tests for the 429 and 402 errors.
- The state of the limit store in the body of `/readyz`. `/readyz` does not fail when Redis does not answer (ADR 0020).
- The tokens that Anthropic wrote to its 1-hour prompt cache, in the usage of each response.
- The passthrough proxy for Anthropic `/v1/messages` and OpenAI `/v1/chat/completions`, with streaming and without streaming.
- Provider keys from environment variables or files, virtual keys from YAML, and model permissions for each tenant.
- The SSE parser and tee relay, with byte-exact golden tests and usage extraction for both API formats.
- Request IDs, JSON access logs with token usage, and `/healthz` and `/readyz` endpoints.
- Connect, first-token, idle and total timeouts, upstream cancellation on client disconnect, and graceful drain on `SIGTERM`.
- The `tollgate serve`, `tollgate init`, `tollgate keys create` and `tollgate config validate` commands.
- Configuration and operations guides, a Claude Code example, and decision records ADR 0016 and ADR 0017.
- SDK tests through the gateway, a `SIGTERM` subprocess test, fuzz tests, and a target to record provider responses.
- The `tollgate version` command. It shows the version, the commit, and the Go version of the binary.
- The `fakeprovider` test server. It speaks the Anthropic Messages API and the OpenAI Chat Completions API wire formats, with streaming and without streaming.
- Tests that use the official Anthropic and OpenAI Go SDKs to read the output of the fake provider.
- The decision records ADR 0001 to ADR 0015, and the glossary.
- The build, test, and lint targets in the `Makefile`, and the CI workflow.
- The contribution guide, the security policy, the code of conduct, and the issue and pull request templates.

[Unreleased]: https://github.com/ykakade/tollgate/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/ykakade/tollgate/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/ykakade/tollgate/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/ykakade/tollgate/releases/tag/v0.1.0
