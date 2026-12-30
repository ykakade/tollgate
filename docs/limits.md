# Rate limits and budgets

This page tells how Tollgate counts requests, tokens and spend, and how far the counts can go over a limit.

Each tenant has its own limits and budgets. All keys of a tenant share them. A key can also have its own budgets, inside the budgets of its tenant. See [configuration](configuration.md#limits) for the fields.

## Rate limits

A tenant can have two rate limits:

- `requests_per_minute`: the number of requests in one minute.
- `tokens_per_minute`: the number of tokens in one minute. Tollgate counts the input, output, cache read and cache write tokens.

### How Tollgate counts

Tollgate uses a sliding-window counter with one-minute windows ([ADR 0004](adr/0004-limit-state.md)). It keeps one counter for the current minute and one for the previous minute. The estimate for the last 60 seconds is:

```text
estimate = previous minute × (1 − elapsed part of the current minute) + current minute
```

Tollgate admits a request if the estimate plus the cost of the request is not more than the limit. The cost is 1 for the request limit. For the token limit, the cost is the token estimate of the request: the input estimate ([ADR 0003](adr/0003-token-estimate.md)) and the reserved output tokens ([ADR 0018](adr/0018-reservation-size.md)). After the response, Tollgate replaces the estimate with the tokens that the provider reported.

The endpoint `/v1/messages/count_tokens` uses only the request limit.

### Tolerance

These limits are true for the count of admitted requests:

| Period | Most requests admitted |
| --- | --- |
| One calendar minute, for example 10:04:00 to 10:05:00 | The limit |
| Any 60-second period | 2 × the limit, in the worst case |

The worst case needs a burst at the end of one minute and steady traffic to the end of the next minute. For steady traffic, the count stays near the limit.

`TestThreeCopiesShareOneLimit` in `internal/server/cluster_test.go` checks the tolerance with three Tollgate copies that share one store, with a limit of 50 requests per minute:

| Load | Result in the test |
| --- | --- |
| 180 parallel requests in one minute, 60 to each copy | Exactly 50 admitted |
| 3 requests each second for 4 minutes, 1 to each copy | 49 admitted in each calendar minute. The largest count in a 60-second period is 50. |

The test fails if a calendar minute has more than the limit, if a full minute of overload has less than 90% of the limit, or if a 60-second period has more than 2 × the limit. CI runs it with a memory store and with Redis.

### Response headers

Each response of a tenant with a rate limit has these headers. If the tenant has two rate limits, the headers show the limit with the smallest part left.

| Header | Value |
| --- | --- |
| `ratelimit-limit` | The limit for one minute |
| `ratelimit-remaining` | The estimate of the count that the limit still allows |
| `ratelimit-reset` | The seconds to the end of the current minute |
| `retry-after` | Only on status 429: the estimate of the seconds until the limit admits the request |

If a request needs more tokens than `tokens_per_minute`, the limit can never admit it. Tollgate then sends status 429 with `retry-after: 60` and a message that tells you to make the request smaller.

### More than one Tollgate copy

With `store.kind: redis`, all copies use the same counters. One Lua script checks all limits and budgets of a request and changes them, in one Redis round trip. The script is atomic, so parallel requests to different copies cannot pass the limit together.

Each copy uses its own clock to find the current minute. Keep the clocks of all copies in sync with NTP. A clock difference of a few seconds moves the edge of the minute for that copy by the same time.

## Budgets

A budget is the largest spend of a tenant in a window, in USD. Tollgate calculates the cost of each request from the [price table](configuration.md#pricing), in micro-USD ([ADR 0011](adr/0011-money.md)).

| Window | Period | Counter |
| --- | --- | --- |
| `month` | The calendar month in UTC | The tenant, or the tenant and the key |
| `session` | All requests with the same explicit or derived session ID. The spend ends 24 hours after the last request of the session. | The tenant and the session ID, or the tenant, the key and the session ID |

Without `x-tollgate-session`, Tollgate derives a session ID from the original prompt prefix by default. Requests without a derivable prefix have no session budget. See [agent features](agent-features.md). A session ID has 1 to 128 visible ASCII characters, with no spaces. For other values, Tollgate sends status 400.

| Mode | When the budget has no money left for a request |
| --- | --- |
| `hard` | Tollgate sends status 402 with the error type `budget_exceeded`. The Anthropic and OpenAI SDKs do not send the request again. |
| `soft` | Tollgate sends the request, and writes a `soft budget exceeded` warning to the log. |

### Key budgets

A key can have its own budgets, with the same windows and modes as the budgets of its tenant ([ADR 0037](adr/0037-key-budgets-and-alerts.md)). Use them to give each person, computer or agent a part of the tenant budget.

A request with the key must fit in each budget of the tenant and in each budget of the key. Tollgate reserves the estimated cost against all of them in one atomic step, and a refused request changes no counter. If a request does not fit, the 402 message names the budget:

| Budget that refused | Start of the 402 message | `denied_by` in the access log |
| --- | --- | --- |
| Month budget of the tenant | `The tenant "team" does not have sufficient budget for this request.` | `budget_month` |
| Session budget of the tenant | `The session "s1" does not have sufficient budget for this request. The session budget of the tenant "team" is ...` | `budget_session` |
| Month budget of the key | `The key "laptop" of the tenant "team" does not have sufficient budget for this request.` | `key_budget_month` |
| Session budget of the key | `The session "s1" of the key "laptop" does not have sufficient budget for this request.` | `key_budget_session` |

To give a key its own month budget, do these steps:

1. Add `budgets` to the entry of the key in the `keys` list of the tenant:

   ```yaml
   tenants:
     - id: team
       keys:
         - id: laptop
           hash: sha256:...
           budgets:
             - window: month
               limit_usd: 20
         - id: ci
           hash: sha256:...
       models: [claude-sonnet-5-5]
       budgets:
         - window: month
           limit_usd: 50
   ```

2. Restart Tollgate.

Result: The key `laptop` can spend 20 USD in a month. The keys `laptop` and `ci` together can spend 50 USD in a month. A key without `budgets` uses only the budgets of the tenant, as before.

The reservation, the settle step, the stream cutoff, the [model downgrade](#model-downgrade), the store failure rules and the restore at start apply to key budgets in the same way. The `x-tollgate-session-remaining-usd` header shows the smaller amount if the tenant and the key both have a session budget.

### Spend alerts

A tenant and a key can have spend alerts ([ADR 0037](adr/0037-key-budgets-and-alerts.md)). An alert fires when the spend of a budget reaches a part of its limit, one time for each part in each window: one time in each month for a month budget, and one time in each session for a session budget.

The alerts of a tenant apply to the budgets of the tenant. The alerts of a key apply to the budgets of the key. A key does not use the alerts or the webhook of its tenant.

To get an alert at 50%, 80% and 100% of the month budget, do these steps:

1. Set a signing secret in the environment of Tollgate, for example `TOLLGATE_ALERT_SECRET`. Give the same secret to the receiver of the webhook.
2. Add `alerts` to the tenant:

   ```yaml
   tenants:
     - id: team
       budgets:
         - window: month
           limit_usd: 50
       alerts:
         at_ratios: [0.5, 0.8, 1]
         webhook:
           url: https://hooks.example.com/tollgate
           secret: env:TOLLGATE_ALERT_SECRET
   ```

3. Restart Tollgate.

Result: When the month spend first reaches 25 USD, 40 USD and 50 USD, Tollgate fires one alert for each.

Tollgate checks the alerts after each request, with the real cost of the request and the open reservations of other requests. If a hard budget refuses a request, Tollgate counts the budget as full, so an alert at `1` fires also when the reservation of the request, not the spend, is too large. A soft budget can go over its limit, so you can use ratios over 1, for example `1.5`.

Each alert has these records:

| Record | Value |
| --- | --- |
| Warning log `budget alert` | `alert_id`, `tenant_id`, `key_id`, `budget` (`tenant` or `key`), `window`, `period`, `mode`, `threshold`, `limit_micro_usd` and `spend_micro_usd`. |
| Metric `tollgate_budget_alerts_total` | One count for each alert, with the labels `tenant`, `key`, `window` and `threshold`. |
| Webhook request | Only if the owner has a `webhook`. See below. |

`period` is the month in the form `2026-11` for a month budget, and the session ID for a session budget.

#### Webhook requests

Tollgate sends a `POST` request with `Content-Type: application/json` and this body:

```json
{
  "id": "0c3a1d9e6b0f4f7e8a2d5c1b9e7f3a64",
  "time": "2026-11-29T10:20:30Z",
  "tenant_id": "team",
  "key_id": "laptop",
  "budget": "key",
  "window": "month",
  "period": "2026-11",
  "mode": "hard",
  "threshold": 0.8,
  "spend_micro_usd": 16000000,
  "limit_micro_usd": 20000000,
  "spend_usd": "16.00",
  "limit_usd": "20.00"
}
```

A tenant budget has no `key_id`. `id` is the same for each delivery of one alert, so the receiver can drop a second delivery.

The request has two headers:

| Header | Value |
| --- | --- |
| `x-tollgate-timestamp` | The Unix time of the request, in seconds. |
| `x-tollgate-signature` | `sha256=` and the hex HMAC-SHA256 of the timestamp, a `.`, and the body, with the secret. |

To check a request, calculate the HMAC of the timestamp, `.`, and the raw body with the secret, and compare it with the header in constant time. Also refuse a timestamp that is more than a few minutes old. For example, with OpenSSL:

```sh
printf '%s.%s' "$TIMESTAMP" "$BODY" | openssl dgst -sha256 -hmac "$TOLLGATE_ALERT_SECRET"
```

Tollgate sends the webhook requests in the background, so a slow or failed receiver never makes a request slow or makes it fail:

- Each attempt has a timeout of 5 seconds. Tollgate does not follow redirects.
- After a network error, a 5xx status or a 429 status, Tollgate tries again after 1 second and then after 2 seconds: 3 attempts at most. A different 4xx status ends the delivery.
- At most 256 alerts wait for a delivery. If the queue is full, Tollgate drops the webhook request and writes an `alert webhook dropped` warning. The log line and the metric of the alert stay.
- A failed delivery writes an `alert webhook failed` warning. `tollgate_alert_webhooks_total` counts the results: `sent`, `failed` and `dropped`.
- At shutdown, Tollgate waits up to 5 seconds for the queued alerts.

#### Once only

With `store.kind: redis`, all copies share the alert claims in Redis, so each alert fires one time for all copies. With `store.kind: memory`, each alert fires one time in the process. In these cases an alert can fire again:

- With `store.kind: memory`, after a restart. The spend comes back from the usage file, but the claims do not.
- If Redis fails when Tollgate claims the alert. Each copy then fires the alert one time.
- For a session budget, if the session continues more than 24 hours after the alert.

#### Alerts from Prometheus

Tollgate also shows the month budgets as gauges, so you can write alert rules in Prometheus:

| Metric | Labels | Value |
| --- | --- | --- |
| `tollgate_budget_limit_micro_usd` | `tenant`, `key`, `window` | The limit of each month budget. |
| `tollgate_budget_spend_micro_usd` | `tenant`, `key`, `window` | The spend of each month budget, with the open reservations, at the last request that the copy saw. |

`key` is empty for a budget of the tenant. Each copy shows the spend that it saw, so use `max` across the copies:

```text
# Month budgets at 80% or more
max by (tenant, key) (tollgate_budget_spend_micro_usd)
  / max by (tenant, key) (tollgate_budget_limit_micro_usd) >= 0.8
```

Session budgets have no gauge, because the number of sessions has no bound. Use the spend alerts for them.

### Model downgrade

A tenant can use a cheaper model when a budget is near its limit, instead of status 402. Then a long agent task can finish ([ADR 0035](adr/0035-budget-downgrade.md)).

For each request to a model in `downgrade.models`, Tollgate checks the budgets of the tenant. The request goes to the cheaper route model in these cases:

- The spend of a budget, with the reservation of the request, is at `downgrade.at_ratio` of its `limit_usd` or more. This applies to hard and soft budgets.
- A hard budget has no money for the requested model, but it has money for the cheaper model.

If a hard budget has no money for the cheaper model too, Tollgate sends status 402. Rate limits do not cause a downgrade.

To downgrade requests near the budget, do these steps:

1. Make sure that the tenant has a budget and can use the two models:

   ```yaml
   models: [claude-opus-5-5, claude-sonnet-5-5]
   budgets:
     - window: month
       limit_usd: 50
   ```

2. Add the downgrade to the tenant:

   ```yaml
   downgrade:
     at_ratio: 0.9
     models:
       claude-opus-5-5: claude-sonnet-5-5
   ```

3. Restart Tollgate.

Result: When the month spend is at 45 USD or more, requests for `claude-opus-5-5` go to the targets of the `claude-sonnet-5-5` route.

To downgrade only when the budget has no money for the requested model, set `at_ratio` to `1`.

A downgraded request has these records:

| Record | Value |
| --- | --- |
| Response header `x-tollgate-downgraded-to` | The route model that replaced the requested model, for example `claude-sonnet-5-5`. `x-tollgate-model` shows the model of the target. |
| Warning log `budget downgrade` | `route_model`, `downgraded_to`, `reason` (`near_limit` or `no_budget`), `window`, `limit_micro_usd`, `spend_micro_usd`, `at_ratio`, and `key_id` (empty for a tenant budget). |
| Access log and usage event | `downgraded_to`. `route_model` stays the model that the client sent. |
| Metric `tollgate_budget_downgrades_total` | One count for each downgraded request, with the labels `route`, `to` and `window`. |

If Tollgate refuses the configuration, read the error message. It names the model that is not in the `models` list of the tenant, or that has no route for the same API.

A downgraded request does not use the prompt cache of the requested model. The first request after the downgrade can cost more input than a cache read.
Near the limit, a request keeps the reservation of the requested model until it settles. A downgraded request in the `no_budget` case reserves the cost of the cheaper model.

### Reserve and settle

1. Before Tollgate sends a request, it reserves the estimated cost against each budget ([ADR 0005](adr/0005-budgets.md)). The estimate is the cost of the input estimate and of the smaller of `max_tokens` (or `max_completion_tokens` or `max_output_tokens` of the OpenAI APIs) and `reservation.output_tokens` ([ADR 0018](adr/0018-reservation-size.md)). The input estimate uses the cache ratio of the session, see [cache-aware reservations](#cache-aware-reservations).
2. A hard budget admits the request only if the spend, with all open reservations, plus the new reservation is not more than the limit.
3. After the response, Tollgate replaces the reservation with the real cost.

These cases change step 3:

- If the provider sends an error status, or no response, the request costs 0. Tollgate removes the reservation.
- If the provider sends a successful response with no usage, the cost is the larger of the reservation and the cost of the input estimate, with the cache ratio of the session as cache reads. The usage event has `usage_estimated: true`.
- If the response stops after its first byte, for example because the client disconnects or the provider fails, the usage is not complete. The provider can charge for output that Tollgate did not receive ([ADR 0039](adr/0039-early-stop-charge.md)):
  - If the provider reported the input usage, the cost is that input, cache read and cache write usage, and the larger of the received output and the reserved output tokens, at the output price. A Messages API stream reports its input usage in its first event, `message_start`, so a Claude Code turn that you stop with Esc costs about its cache reads and its reserved output.
  - Else the cost is the larger of the reservation and the cost of the input estimate and the received output. The Chat Completions and Responses APIs report usage only at the end of a stream.

  The received output is the larger of the output tokens that the provider reported and an estimate from the text of the output deltas. The usage event keeps the usage that the provider reported, and its cost is the charge.

### Cache-aware reservations

Agents send most of their context again in each turn, and the provider reads it from its prompt cache at a much lower price. Tollgate prices the input estimate with the cache ratio of the session ([ADR 0038](adr/0038-cache-aware-reservations.md)):

1. After each successful request of a session, Tollgate keeps its cache ratio: the cache read tokens divided by the input, cache read and cache write tokens. It keeps the ratio in the sticky routing entry of the session, which expires with the `cache_ttl` of the target.
2. The next request of the session reserves that part of its input estimate at the cache read price, and the rest at the input price. The limit store applies the ratio in the same atomic call that checks the budgets.

A request without a session ID, the first request of a session, and the first request after the cache expires reserve all input at the input price. Cache writes do not count for the ratio, so the second turn of a session, which reads what the first turn wrote, also reserves at the full price.

Example with `claude-sonnet-5-5` and a 150,000-token context that the provider has in its cache, measured with `tollgate demo`:

| | Reservation of one turn | 8 parallel turns of a session with a 2 USD hard budget |
| --- | --- | --- |
| Full input price | 0.341 USD | 5 admitted, 3 refused with status 402 |
| Cache ratio of the session | 0.056 USD | 8 admitted |

The real cost of each turn was 0.015 USD.

The input estimate also leaves out the base64 data of images, because the providers count an image by its pixels and not by its bytes. Each image counts as the smaller of its byte estimate and 4,800 tokens. A base64 PDF document keeps its bytes in the estimate.

### Worst-case overspend

A hard budget can go over its limit, because the real output of a request can be larger than its reserved output. The largest overspend is the sum, over the requests that are open at the same time, of:

```text
(max_tokens − reserved output tokens) × output price
+ (real input tokens − estimated input tokens) × input price, if the estimate is too low
```

Cache writes cost more than input tokens, so a cache write adds its extra price to the second line. A request that reads less of the cache than the cache ratio of its session predicts, for example after a change of the system prompt or a fallback to another target, adds its input tokens that the cache did not read, at the input price less the cache read price. An image that the provider counts at more than 4,800 tokens adds the extra tokens at the input price.

Example with the prices of `claude-sonnet-5-5` in `pricing.yaml` (10 USD for each million output tokens), the default `reservation.output_tokens` of 4,096, and clients that send `max_tokens: 32000`:

- One open request can go over its reservation by (32,000 − 4,096) × 10 / 1,000,000 = 0.28 USD.
- With 10 requests open at the same time, the budget can go over its limit by 2.80 USD, and the input error.

To make the overspend smaller, set `reservation.output_tokens` to the `max_tokens` of your clients. Then a budget refuses requests earlier.
The [Claude Code example](../examples/claude-code/README.md) sets it to 32,000. With the cache ratio, a turn of a 150,000-token cached `claude-opus-5-5` context then reserves about 0.67 USD: 0.03 USD of cache reads and 0.64 USD of output. The 5 USD session budget of the example admits 7 such turns in parallel, and 3 without the cache ratio (`TestClaudeCodeExampleParallelCachedTurns`).
The default stays 4,096, because most agent turns use far fewer output tokens than their `max_tokens`, and a larger default would refuse parallel turns of a cached session again. The stream cutoff below limits the output of each stream.
`TestClaudeCodeExampleHoldsSessionBudget` in `internal/server/example_test.go` loads that example and sends requests that use their full `max_tokens`. The 5 USD session budget admits 7 requests and the spend is 4.48 USD. With the default of 4,096, it admits 8 requests and the spend is 5.12 USD.

A request without an output limit (OpenAI permits this) has no bound. Its output can be as large as the model allows.

`TestWorstCaseOverspend` in `internal/server/cluster_test.go` checks the bound with three Tollgate copies that share one budget. In the test, 120 parallel requests each reserve 223 micro-USD and use all of their `max_tokens`, at a cost of 2,023 micro-USD each. The budget of 10,000 micro-USD admits 44 requests. The spend is 89,012 micro-USD, and the bound is 89,200 micro-USD.

Tollgate now applies an approximate cutoff to successful event streams with hard budgets. It uses reported input usage and an output estimate.
Non-stream responses retain the admission-only bound above. Concurrent streams, token estimate error and cancellation delay can still cause overspend.
See [agent features](agent-features.md#budgets-and-projection) and [ADR 0029](adr/0029-stream-budget-cutoff.md).

## When the limit store fails

With `store.kind: redis`, Redis can fail. Tollgate then works as follows ([ADR 0006](adr/0006-store-failure.md)):

| Tenant | Result |
| --- | --- |
| Has a hard budget, or the key has a hard budget | Status 503 with `retry-after: 5`. Tollgate does not send the request. |
| Has no hard budget | Tollgate sends the request. Each copy uses local rate limits with the same values. Soft budgets record no spend, and no spend alert fires. |

After a Redis error, each copy uses only its local limits for 5 seconds. Then one request tests Redis. If the test succeeds, all requests use Redis again. If the test fails, the copy starts a new 5-second backoff. This prevents a wait for the Redis timeout on each request.

`/readyz` stays ready when Redis fails, and its body shows `"store":"unavailable"` ([ADR 0020](adr/0020-readyz-store.md)).

If the settle step fails, the reservation stays in the budget until the end of the period. The budget then counts more spend than the real spend, which is the safe direction.

## Restarts

With `store.kind: memory`, Tollgate reads the usage file at start, before it accepts requests. It adds the spend of the current month and of the sessions of the last 24 hours to the budgets of the tenants and of the keys ([ADR 0019](adr/0019-rebuild-spend.md)). The rate limit counters and the spend alert claims start empty.

With `store.kind: redis`, Redis keeps the counters. Tollgate reads JSONL for the admin index, but does not restore Redis counters from it.
