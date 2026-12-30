# Operations

This page tells you how to start and stop Tollgate, how to check its health, how to run more than one copy, and how to read its logs and its usage file.

## Start Tollgate

Prerequisites:

- A valid configuration file. See [configuration](configuration.md).
- The environment variables that the `api_key` fields name.

1. Check the configuration file:

   ```sh
   tollgate config validate -config tollgate.yaml
   ```

2. Start Tollgate:

   ```sh
   tollgate serve -config tollgate.yaml
   ```

Result: Tollgate writes the lines `server started` and `admin port started` with their addresses to standard error. With tracing on, it also writes `tracing started`.

With `store.kind: memory`, Tollgate first reads the usage file and writes the line `spend restored from the usage file` with the number of events and the spend of the month. See [restarts](limits.md#restarts).

If Tollgate does not start, read the messages on standard error. Each message tells what failed and what to do.

## Health endpoints

| Endpoint | Status 200 | Status 503 |
| --- | --- | --- |
| `GET /healthz` | The process runs. | Not used. |
| `GET /readyz` | Tollgate accepts requests. | Tollgate drains and does not accept new requests. |

Use `/healthz` for a liveness probe and `/readyz` for a readiness probe.

In an image or a host without `curl`, run `tollgate healthcheck`. It sends a request to `http://127.0.0.1:8080/healthz` and exits with 0 only if the status is 200. Use `-url` for another address and `-timeout` for another time limit (default 3s). The `HEALTHCHECK` of the Docker image runs this command. See [Run with Docker](quickstart.md#run-with-docker).

The body of `/readyz` has the state of the limit store, for example `{"status":"ready","store":"ok"}`. If Redis does not answer, the body has `"store":"unavailable"`, and the status stays 200 ([ADR 0020](adr/0020-readyz-store.md)). Monitor this field to find a Redis outage.

## Metrics and traces

Prometheus reads `GET /metrics` on the admin port, by default `127.0.0.1:9090`. To send traces, set `telemetry.otlp_endpoint`.
See [observability](observability.md) for the metrics, the spans, the admin token, and the Grafana dashboard.

## Run more than one copy

Prerequisites:

- A Redis server that all copies can reach.
- The same configuration file for all copies.

1. Set the Redis URL in an environment variable, for example `REDIS_URL=redis://redis:6379/0`.
2. In the configuration file, set the store:

   ```yaml
   store:
     kind: redis
     redis_url: env:REDIS_URL
   ```

3. Start each copy with `tollgate serve`.
4. Put the copies behind a load balancer.

Result: All copies share the rate limits and the budgets of each tenant. See [more than one Tollgate copy](limits.md#more-than-one-tollgate-copy).

If Redis is not available at start, Tollgate starts and writes a warning. Rate limits then use local limits, and requests of tenants with a hard budget get status 503 until Redis is available. See [when the limit store fails](limits.md#when-the-limit-store-fails).

Keep the clocks of all copies in sync with NTP. Each copy uses its own clock for the rate limit windows.

## Stop Tollgate

When Tollgate gets `SIGTERM` or `SIGINT`, it drains ([ADR 0013](adr/0013-graceful-drain.md)):

1. `/readyz` gets status 503, so the load balancer stops sending new requests.
2. The listener stays open. New requests get status 503 with `retry-after: 5`.
3. Open requests and streams continue for up to `server.drain_timeout`.
4. When all requests are done, or when `drain_timeout` ends, Tollgate cancels the remaining requests and stops.

A second `SIGTERM` or `SIGINT` cancels the open requests at once.

Do not give the orchestrator a termination grace period that is shorter than `drain_timeout`. If the grace period is shorter, the orchestrator stops Tollgate before the streams finish.

If no request is open, Tollgate stops at once and closes the listener. To give the load balancer time to read `/readyz`, add a short delay before the signal, for example a Kubernetes `preStop` sleep.

## Logs

Tollgate writes one JSON line to standard error for each request. The message of the line is `request done`.

Tollgate writes each log line directly to standard error while standard error accepts it. A regular file gets the line before the request ends. On Linux and Darwin, a pipe gets the line before the request ends when the pipe has space and the line is at most 4096 bytes or 512 bytes. On Linux, Tollgate writes a pipe through a private nonblocking descriptor when `/proc/self/fd` is available. If not, and on Darwin, it checks the pipe with `poll` before the write. Tollgate does not change the flags of standard error. Terminals, Windows, other platforms and large lines use a log buffer of 4 MiB. A slow or stopped reader of standard error then does not block requests. If the reader stops and the buffer becomes full, Tollgate drops new access log lines and serves requests. `WARN` and `ERROR` lines use one eighth of the buffer, so Tollgate keeps them longer. If that part is also full, Tollgate drops them too. Tollgate counts dropped lines and lines lost by a failed write in `tollgate_log_lines_dropped_total`. When the reader works again, Tollgate writes one `log lines dropped` warning. The warning has a `dropped` field with the number of lines since the last warning. If a write to standard error fails, Tollgate discards the unwritten bytes and continues. At shutdown, Tollgate waits up to 2 s to write the buffer. If the reader stays stopped, the other lines do not arrive. A crash or `SIGKILL` loses the lines in the buffer. See [ADR 0042](adr/0042-log-buffer.md).

Tollgate never logs request bodies, response bodies, client keys or provider keys ([ADR 0010](adr/0010-logging.md)).

| Field | Description |
| --- | --- |
| `request_id` | The ID of the request. The client gets the same ID in the `x-request-id` header. |
| `method`, `path`, `status` | The request and the status that Tollgate sent. Status 499 means that the client disconnected before the response started. |
| `tenant_id`, `key_id` | The tenant and the key of the request. |
| `api`, `route_model`, `stream` | The API format, the model name that the client sent, and the stream setting. |
| `provider`, `provider_model`, `attempts` | The target that got the request, and the number of upstream requests. |
| `input_tokens`, `output_tokens` | The tokens that the provider reported. `input_tokens` does not include cache tokens. |
| `cache_read_tokens`, `cache_write_tokens` | The tokens that the provider read from or wrote to its prompt cache. |
| `reasoning_tokens` | The part of `output_tokens` that the model used to reason. Only OpenAI reports it. |
| `usage_estimated` | `true` if the provider reported no usage. Then `input_tokens` is an estimate from the body size ([ADR 0003](adr/0003-token-estimate.md)). |
| `cost_micro_usd` | The cost of the request in micro-USD, from the price table. |
| `session_id` | The value of the `x-tollgate-session` header, if the request has one. |
| `denied_by` | The limit that refused the request: `rate_limit`, `budget_month`, `budget_session`, `key_budget_month`, `key_budget_session` or `runaway`. |
| `ttft_ms` | The time from the start of the request to the first byte of the response body. |
| `duration_ms` | The time of the full request. |
| `overhead_us` | The time in Tollgate before the upstream request, without the time to read the request body. |
| `bytes_in`, `bytes_out` | The size of the request body and of the response body. |
| `upstream_request_id` | The request ID of the provider, for support requests to the provider. |
| `error` | Why the request failed or stopped early, if it did. |

Tollgate also writes these warnings:

| Message | Meaning |
| --- | --- |
| `soft budget exceeded` | A request took a soft budget over its limit. The line has the key for a key budget, the window, the limit and the spend. |
| `budget alert` | The spend of a budget reached a ratio of `alerts.at_ratios` for the first time in its window. See [spend alerts](limits.md#spend-alerts). |
| `alert webhook failed` | Tollgate could not deliver a spend alert to its webhook after all attempts. The line has the alert ID and the error, but not the URL. |
| `alert webhook dropped` | The webhook queue was full, or the server was stopping, so Tollgate did not send a spend alert to its webhook. |
| `alert claim failed` | Tollgate could not claim a spend alert in the limit store, so it fired the alert. |
| `limit store failed` | A call to Redis failed. The line has the operation: `admit`, `settle`, `claim` or `ping`. |
| `settle failed` | Tollgate cannot replace the reservation of a request with its real cost. The reservation stays until the end of the period. |
| `upstream attempt failed, trying again` | An upstream failure caused a retry or fallback. The line names the current and next targets. |
| `circuit breaker changed` | A breaker changed state. The line names the provider, model, region, and old and new states. |
| `usage events dropped` | At shutdown: the number of usage events that Tollgate did not write, because the queue was full or the file failed. |
| `log lines dropped` | The log buffer was full, so Tollgate dropped lines. The `dropped` field has the number of lines since the last warning. |
| `spans not sent to the OTLP receiver. Tollgate drops spans until the receiver is available.` | An export of spans failed. Tollgate writes this line one time until an export works again. Then it writes `spans sent to the OTLP receiver again` at the `info` level. |
| `spans not sent at shutdown` | At shutdown: Tollgate could not send the last spans in 5 seconds. |

Tollgate writes `admin port failed` at the `error` level if the admin port stops because of an error. The data plane continues.

## Usage file

With `usage.sink: jsonl`, Tollgate adds one JSON line to `usage.path` for each request that has a valid key and a model. Tollgate writes the lines in a separate goroutine, so a slow disk does not make requests slower. At shutdown, Tollgate writes all events in the queue before it stops.

The fields are the fields of the access log line with the same names, and these fields:

| Field | Description |
| --- | --- |
| `ts` | The start time of the request, in UTC. |
| `cache` | `bypass`. The exact cache is not in this version. |
| `cache_write_1h_tokens` | The part of `cache_write_tokens` that the provider wrote to its 1-hour cache. Only Anthropic reports it. |
| `ttft_ms` | `null` if no byte of the response arrived. |

This version does not rotate the usage file. Tollgate reads the full file at each start, so a large file makes the start slower. Do not remove the events of the current month while Tollgate uses a memory store: the budgets read their spend from the file.
## Errors after the first byte

If the provider stops or fails after Tollgate sent the first byte of a stream, Tollgate does not send the request again ([ADR 0007](adr/0007-fallback.md)). It adds an error event to the stream and closes it:

- Anthropic routes get `event: error` with an `error` object.
- OpenAI routes get a `data:` line with an `error` object.
- The Responses API gets a `response.failed` event. Its `response.error` object has the code `server_error` and the Tollgate message.

The official Anthropic and OpenAI SDKs show these events as errors. The access log keeps the usage that the provider sent before the failure.

## If a request fails

Read the request ID, the response headers, and the `request done` log line.
A 502 with target names means no target could complete the request before the response started.
A `no_target` denial means every target was blocked by a breaker, a busy test attempt, or a cooldown.
Wait for `retry-after`, or check provider health and the [reliability settings](reliability.md).
The last upstream error status passes through when no attempt remains.

Each process keeps its own breakers, cooldowns, and retry budget. Redis shares rate limits and spend, but not this health state.
