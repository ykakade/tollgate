# Configuration

This page describes each field of the Tollgate configuration file.

Tollgate reads one YAML file. The default path is `tollgate.yaml`. To use a different path, give the `-config` flag to `tollgate serve` or `tollgate config validate`.

To make a starter file, run this command:

```sh
tollgate init > tollgate.yaml
```

## Rules for all fields

- A field that Tollgate does not know is an error. This stops typos.
- Use one YAML document in the file. Tollgate refuses additional documents.
- Durations use Go syntax, for example `500ms`, `30s` or `10m`.
- Sizes are a number of bytes, or a number with `KiB`, `MiB` or `GiB`, for example `16MiB`.
- If you omit a field that has a default, Tollgate uses the default. Zero also selects the default, except for `retry.budget_ratio`.
- `tollgate config validate` shows all errors at once, each with its line number.

## Top level

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `version` | number | none | The version of the file format. Set it to `1`. |
| `server` | mapping | | The data plane and the admin port. |
| `store` | mapping | | The store of the rate limit and budget counters. |
| `usage` | mapping | | The usage events. |
| `pricing` | mapping | | The price table. |
| `reservation` | mapping | | The size of budget reservations. |
| `providers` | mapping | | The upstream services, by name. |
| `routes` | list | | One route for each model name that clients send. |
| `tenants` | list | | The users or teams, with their keys. |
| `retry` | mapping | | The attempt limit and retry budget. |
| `breaker` | mapping | | The circuit breaker settings. |
| `telemetry` | mapping | | The traces. |

## server

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `listen` | text | `:8080` | The address of the data plane, as `host:port`. |
| `max_body_bytes` | size | `16MiB` | The largest request body that Tollgate accepts. The maximum value is `1GiB`. A larger body gets status 413. |
| `drain_timeout` | duration | `10m` | After `SIGTERM`, the longest time that open requests can continue. See [operations](operations.md). |
| `admin_listen` | text | `127.0.0.1:9090` | The address of the admin port, as `host:port`. It serves the dashboard, admin API and `/metrics`. Use a port that is different from `listen`. |
| `admin_token` | reference | none | The bearer token of the admin port, as `env:NAME` or `file:/path`. Necessary if `admin_listen` is not a loopback address. |
| `pprof` | boolean | `false` | `true` adds the Go profiles under `/debug/pprof/` on the admin port. |

The admin port is separate from the data plane, so clients cannot read the metrics or the profiles. See [observability](observability.md#admin-port) and [ADR 0025](adr/0025-admin-port.md).

## store

The store keeps the rate limit and budget counters. See [rate limits and budgets](limits.md).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `kind` | text | `memory` | `memory` for one Tollgate copy. `redis` for two or more copies that share their limits. |
| `redis_url` | reference | none | The URL of the Redis server, as `env:NAME` or `file:/path`. Use the format `redis://[user:password@]host:port/db`, or `rediss://` for TLS. Necessary if `kind` is `redis`. |

The URL is a reference, because it can contain a password. If the URL has no query, Tollgate uses a connect timeout of 1 s, a read and write timeout of 500 ms, and 1 retry. To use other values, add the go-redis options to the query, for example `?read_timeout=1s`.

This version connects to one Redis server. It does not support Redis Cluster or Sentinel.

## usage

Tollgate writes one usage event for each request that has a valid key and a model. The event has the tokens, the cost and the timing of the request. See [operations](operations.md#usage-file) for the format.

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `sink` | text | `jsonl` | `jsonl` to write the events to a file. `none` to write no events. |
| `path` | path | `./data/usage.jsonl` | The usage file. A relative path starts at the directory of the configuration file. Tollgate makes the file and its directory if they do not exist. |
| `queue_size` | number | `10000` | The number of events that can wait for the file. If the queue is full, Tollgate drops the event. The request does not wait. |

With `store.kind: memory`, Tollgate reads the usage file at start to rebuild the spend of the budgets. If `sink` is `none`, a restart sets the spend to 0.

## pricing

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `file` | path | the table in the binary | The price table. A relative path starts at the directory of the configuration file. |

The binary has a copy of [`pricing.yaml`](../pricing.yaml). That table has the Anthropic models that `tollgate init` adds. To change prices or to add models, copy `pricing.yaml`, change the copy, and set `file` to its path. When you set `file`, Tollgate uses only that file.

Each entry gives the prices of one model from a date:

```yaml
- provider: anthropic          # a provider name or a provider kind
  model: claude-sonnet-5-5     # the model of the target
  effective_from: 2026-10-24   # the first day of these prices
  micro_usd_per_mtok:          # micro-USD for each million tokens
    input: 2000000             # 2 USD
    output: 10000000
    cache_read: 100000
    cache_write: 2500000       # writes to the 5-minute cache
    cache_write_1h: 4000000    # writes to the 1-hour cache; if 0, cache_write
  long_context:                # optional
    above_prompt_tokens: 100000
    micro_usd_per_mtok: {input: 500000, output: 2500000}
```

- Tollgate finds the entry of a target with the provider name first, then with the provider kind. Use the provider name for a provider with other prices. An `ollama` target without an entry costs 0.
- Tollgate uses the entry with the latest `effective_from` that is not after the request. To change a price, add an entry with a new date. Do not change an old entry.
- If a prompt has more tokens than `above_prompt_tokens`, Tollgate uses the `long_context` prices for the full request. The prompt counts the input, cache read and cache write tokens.
- If a tenant has a budget, each non-Ollama target of its models must have a price. Vertex prices must be explicit.
- If a target has no price and the tenant has no budget, the cost of its requests is 0 in the usage events.

## reservation

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `output_tokens` | number | `4096` | The largest number of output tokens that a request reserves against a budget. A request with a lower `max_tokens` reserves its `max_tokens`. Tollgate also reads `max_completion_tokens` of the Chat Completions API and `max_output_tokens` of the Responses API. The maximum value is 10,000,000. |

A larger value makes the [worst-case overspend](limits.md#worst-case-overspend) smaller. Then a budget refuses requests earlier. See [ADR 0018](adr/0018-reservation-size.md).
The input part of a reservation uses the cache ratio of the session, so for an agent with a warm prompt cache the output part is most of the reservation. See [cache-aware reservations](limits.md#cache-aware-reservations).
Set the value to the `max_tokens` of your clients. Claude Code sends `max_tokens: 32000`, so the [Claude Code example](../examples/claude-code/README.md) uses 32000.

## providers

Each key of `providers` is a provider name. Use letters, digits, `.`, `_` and `-`, with 64 characters or fewer. The name shows in the `x-tollgate-provider` header and in the logs.

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `kind` | text | none | The wire format of the provider: `anthropic`, `openai`, `vertex` or `ollama`. Use `ollama` for local models. |
| `base_url` | URL | depends on `kind` | The URL of the provider. Do not add `/v1`. Tollgate adds the request path, for example `/v1/messages`. |
| `project` | text | none | The Google Cloud project ID. Required only for `vertex`. |
| `region` | text | none | The Vertex location, such as `global` or `us-east5`. Required only for `vertex`. |
| `api_key` | reference | none | The provider key, as `env:NAME` or `file:/path`. If you omit it, Tollgate sends no key, for example to a local Ollama. |

The default URL is `https://api.anthropic.com` for Anthropic, `https://api.openai.com` for OpenAI, and `http://localhost:11434` for Ollama.
Vertex derives its URL from `region`. A `base_url` override must still omit `/v1`.
Vertex uses Google Application Default Credentials and refuses `api_key`. See [cloud targets](reliability.md#cloud-and-local-targets).

Do not put a provider key in the configuration file. Tollgate refuses keys in plain text, because the file can go into version control.

- `env:NAME` reads the environment variable `NAME`. If the variable is not set or is empty, the file is not valid.
- `file:/path` reads the file and removes the spaces and line ends at the start and the end. A relative path starts at the directory of the configuration file.

## routes

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `model` | text | none | The model name that clients send in the `model` field. |
| `api` | text | none | The API format of the route: `anthropic` for `/v1/messages`, `openai` for `/v1/chat/completions` and `/v1/responses`. |
| `targets` | list | none | An ordered list of 1 to 10 targets. Tollgate skips blocked targets and applies the [retry rules](reliability.md). |
| `timeouts` | mapping | | The four timeouts of the upstream request. |

Two routes can have the same `model` only if they have a different `api`.

An `openai` route serves `/v1/chat/completions` and `/v1/responses`. Each target of a route that Responses API clients use, such as Codex CLI, must support `/v1/responses`. See [ADR 0036](adr/0036-responses-api.md).

### targets

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `provider` | text | none | The name of a provider. Anthropic routes accept `anthropic` and `vertex`. OpenAI routes accept `openai` and `ollama`. |
| `model` | text | the `model` of the route | The model name that Tollgate sends to the provider. If it is different, Tollgate changes only the `model` value in the request body. |

### timeouts

[ADR 0016](adr/0016-timeouts.md) gives the details of each timeout. No timeout can be longer than `total`.

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `connect` | duration | `5s` | The longest time to get a connection to the provider. |
| `first_token` | duration | `30s` | The longest time from a ready connection to the first byte of the response body. For a request that does not stream, this includes the full time of the response. |
| `idle` | duration | `60s` | The longest time between two parts of the response body. It is also the longest time to write one part to the client. |
| `total` | duration | `15m` | The longest time for one upstream attempt. Each retry starts new timers. |

Provider connections use TCP keepalive. The first probe goes after 10 s with no traffic, and the next probes go every 2 s. On Linux, Tollgate also sets `TCP_USER_TIMEOUT` to 28 s. A dead idle connection closes in 28 s on Linux and in 24 s on other platforms. Both are below the default `first_token` timeout of 30 s. A slow upload that receives acknowledgements stays open.

## retry

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `max_attempts` | number | `3` | The largest number of upstream attempts per request, including the first. Use 1 to 10. |
| `budget_ratio` | number | `0.1` | The ratio of extra attempts to recent requests, from 0 to 1. Explicit `0` retains only the floor of 10. |

See [reliability](reliability.md#retry-budget) for the shared budget within one process and its window.

## breaker

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `failure_ratio` | number | `0.5` | The ratio of failed attempts that opens a breaker. Use more than 0 and at most 1. |
| `min_requests` | number | `20` | The minimum number of attempts in the recent minute before a breaker can open. Use 1 to 1000000. |
| `open_for` | duration | `30s` | The time an open breaker refuses requests before one test attempt. |

Breakers and 429 cooldowns are local to each process. See [reliability](reliability.md#circuit-breakers).

## telemetry

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `otlp_endpoint` | URL | empty | The URL of an OTLP/HTTP receiver, for example `http://localhost:4318`. Tollgate adds `/v1/traces` if the path does not end with it. Empty turns tracing off. |

Tollgate sends spans in the OTLP JSON encoding. The `OTEL_EXPORTER_OTLP_HEADERS` environment variable can add request headers, for example a key of a tracing service. See [traces](observability.md#traces).

## tenants

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `id` | text | none | The name of the tenant. Use letters, digits, `.`, `_` and `-`, with 64 characters or fewer. |
| `keys` | list | empty | The virtual keys of the tenant. |
| `models` | list of text | none | The route model names that the keys of the tenant can use. Each name must have a route. |
| `limits` | mapping | no limits | The rate limits of the tenant. |
| `budgets` | list | none | The budgets of the tenant. |
| `downgrade` | mapping | none | The model downgrade of the tenant. See [downgrade](#downgrade). |
| `alerts` | mapping | none | The spend alerts of the budgets of the tenant. See [alerts](#alerts). |

### limits

All keys of the tenant share the limits. See [rate limits](limits.md#rate-limits).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `requests_per_minute` | number | `0` | The largest number of requests in one minute. `0` means no limit. |
| `tokens_per_minute` | number | `0` | The largest number of tokens in one minute: input, output, cache read and cache write tokens. `0` means no limit. |

### budgets

Each budget has a different window. See [budgets](limits.md#budgets).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `window` | text | none | `month` for the calendar month in UTC. `session` for the requests with the same explicit or derived session ID. |
| `limit_usd` | amount | none | The largest spend in USD, with at most 6 decimal places, for example `50` or `0.25`. |
| `mode` | text | `hard` | `hard` refuses requests with status 402 when the budget has no money left. `soft` only writes a warning to the log. |

### alerts

Spend alerts fire when the spend of a budget first reaches a part of its limit in a window. The alerts of a tenant apply to the budgets of the tenant, and the alerts of a key apply to the budgets of the key. See [spend alerts](limits.md#spend-alerts).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `at_ratios` | list of numbers | none | The parts of the `limit_usd` of each budget at which an alert fires, for example `[0.5, 0.8, 1]`. Use 1 to 10 different numbers, each more than 0 and not more than 10. A number over 1 is for soft budgets. |
| `webhook` | mapping | none | The endpoint that receives each alert. Without it, an alert goes only to the log and the metrics. |
| `webhook.url` | text | none | The http or https URL of the endpoint. Tollgate never writes it to the log. |
| `webhook.secret` | reference | none | The signing secret, as `env:NAME` or `file:/path`. Tollgate signs each request with HMAC-SHA256 of it. Required with `webhook`. |

These rules apply:

- The owner of the alerts must have one budget or more.
- A key does not use the alerts or the webhook of its tenant.


A downgrade sends a request to a cheaper route model when a budget of the tenant is near its limit. The downgrade is off by default. See [model downgrade](limits.md#model-downgrade).

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `at_ratio` | number | `0.9` | The part of the `limit_usd` of a budget at which Tollgate downgrades a request. The spend includes the reservation of the request. Use a number more than 0 and not more than 1. |
| `models` | mapping | none | Each key is a route model that the tenant sends. Its value is the cheaper route model that replaces it. |

These rules apply:

- The tenant must have one budget or more.
- Each key and each value must be in the `models` list of the tenant.
- If a key has a route for an API, the value must have a route for the same API.
- Tollgate applies one step only. If `a` downgrades to `b` and `b` downgrades to `c`, a request for `a` goes to `b`.

### keys

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `id` | text | none | The name of the key, for example the name of a computer. It shows in the logs. |
| `hash` | text | none | The SHA-256 hash of the key, from `tollgate keys create`. |
| `budgets` | list | none | The budgets of the key, with the fields of [budgets](#budgets). A request with the key must fit in these budgets and in the budgets of the tenant. See [key budgets](limits.md#key-budgets). |
| `alerts` | mapping | none | The spend alerts of the budgets of the key, with the fields of [alerts](#alerts). |

To add a key, do these steps:

1. Make a key:

   ```sh
   tollgate keys create -id laptop
   ```

2. Copy the key to a safe location. Tollgate shows the key one time only.
3. Add the two lines that the command shows to the `keys` list of the tenant.
4. Restart Tollgate.

Result: Clients can send requests with the new key.

If Tollgate refuses the key, make sure that the hash in the file is the hash that the command showed.

## Example

```yaml
version: 1

server:
  listen: ":8080"
  admin_listen: "127.0.0.1:9090"
  max_body_bytes: 16MiB
  drain_timeout: 10m

store:
  kind: memory

usage:
  path: ./data/usage.jsonl

providers:
  anthropic:
    kind: anthropic
    api_key: env:ANTHROPIC_API_KEY
  local:
    kind: ollama

routes:
  - model: claude-sonnet-5-5
    api: anthropic
    targets:
      - provider: anthropic
    timeouts:
      first_token: 60s
  - model: local-coder
    api: openai
    targets:
      - provider: local
        model: qwen2.5-coder

pricing:
  file: ./pricing.yaml

telemetry:
  otlp_endpoint: http://localhost:4318

tenants:
  - id: personal
    keys:
      - id: laptop
        hash: sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae
      - id: ci
        hash: sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9
        budgets:
          - window: month
            limit_usd: 10
        alerts:
          at_ratios: [0.8, 1]
    models: [claude-sonnet-5-5, local-coder]
    limits:
      requests_per_minute: 120
      tokens_per_minute: 2000000
    budgets:
      - window: month
        limit_usd: 50
      - window: session
        limit_usd: 5
        mode: soft
    alerts:
      at_ratios: [0.5, 0.8, 1]
      webhook:
        url: https://hooks.example.com/tollgate
        secret: env:TOLLGATE_ALERT_SECRET
```

The key `ci` can spend 10 USD in a month, inside the 50 USD of the tenant. Its alerts go only to the log and the metrics. The alerts of the tenant also go to the webhook.

The `local/qwen2.5-coder` target costs 0 unless the price table has an explicit entry.

## Agent features and dashboard

See [agent features](agent-features.md) for procedures and [admin API](admin-api.md) for data limits.

| Field | Default | Meaning |
| --- | --- | --- |
| `sessions.derive` | `true` | Derive session IDs from the original prompt prefix without an explicit header. |
| `sessions.sticky` | `true` | Prefer the previous successful target of the session. |
| `sessions.warn_ratio` | `0.8` | Warn when settled session spend crosses this fraction, greater than 0 and at most 1. |
| `providers.<name>.cache_ttl` | `5m` | Sticky target lifetime, greater than 0 and at most `24h`. Match the provider prompt cache lifetime. |
| `response_cache.max_bytes` | `64MiB` | Total response-cache size, at most `1GiB`. |
| `response_cache.max_entry_bytes` | `1MiB` | Maximum cached response body, at most `max_bytes`. |
| `routes[].response_cache.enabled` | `false` | Enable the exact response cache for this route. |
| `routes[].response_cache.ttl` | `10m` when enabled | Response lifetime, greater than 0 and at most `24h`. |
| `tenants[].redact.kinds` | Empty | Built-in detectors: `email`, `credit_card`, `ipv4`, `us_ssn`. |
| `tenants[].redact.patterns[].name` | Required | Placeholder name: 1–32 capital letters, digits or underscores; first character is a letter. |
| `tenants[].redact.patterns[].regex` | Required | Go regular expression, at most 1,024 characters, which must not match empty text. |
| `runaway.mode` | `hard` | Runaway agent detection: `hard` refuses with status 422, `soft` only writes a warning, `off` turns it off. |
| `runaway.repeats` | `5` | Number of tool turns with the same failed tool use that stops the agent, from 2 to 1000. |
| `runaway.turns` | `10` | Number of recent tool turns that Tollgate reads, from `runaway.repeats` to 1000. |
| `usage.index_events` | `100000` | In-memory history capacity, at most `10000000` events. |

The binary serves the dashboard automatically on `server.admin_listen`. No separate dashboard process is required.
A configured admin token protects the API, metrics and profiles. Public static dashboard files contain no usage data.
