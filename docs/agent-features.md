# Agent features

This page describes session budgets, runaway agent detection, provider prompt caches, the exact response cache, and personal data redaction.

## Session IDs

Send `x-tollgate-session` with a stable ID for each task. IDs have 1 to 128 visible ASCII characters, without spaces.
The tenant and the session ID identify the budget. Two tenants can use the same ID.

Without that header, Tollgate derives an ID from the original system field and the messages through the first user message.
For a Responses API request, Tollgate uses `prompt_cache_key` if the body has one. Codex CLI sets it to the ID of its conversation. Otherwise Tollgate uses `instructions` and the input items through the first user item ([ADR 0036](adr/0036-responses-api.md)).
The ID starts with `auto-` and contains 32 hexadecimal digits from SHA-256. Prompt text does not enter the usage file.
The hash uses the original JSON bytes, so changes to whitespace or the initial prompt can change the ID.
Requests without a user message have no derived session. Use an explicit ID when the client changes its initial prompt.

```yaml
sessions:
  derive: true
  sticky: true
  warn_ratio: 0.8
```

Set `derive: false` to require explicit session IDs. Session budgets do not apply to requests without a session ID.

## Budgets and projection

Add a session budget to the tenant:

```yaml
budgets:
  - window: session
    limit_usd: 5
    mode: hard
```

The spend expires after 24 hours without a request. A hard budget reserves estimated cost before each request.
An insufficient reservation returns status 402. A soft budget records warnings and permits the request.
The reservation prices the input with the cache ratio of the last request of the session, so a turn with a warm prompt cache reserves the cost of its cache reads, not of uncached input ([cache-aware reservations](limits.md#cache-aware-reservations)).

When settled spend crosses `sessions.warn_ratio`, Tollgate writes a `session budget warning` log and increments a metric.
`x-tollgate-session-remaining-usd` shows the room after the request reservation, before the real cost is known.

For successful event streams, Tollgate also checks cumulative reported input usage and an output estimate from text bytes.
At the hard limit, it cancels the provider request and sends an error event in the caller's API format.
It does not retry that stream. The usage event has `budget_cutoff: true`.

This cutoff is approximate. Providers can produce output before cancellation, and text bytes are an estimate of tokens.
Concurrent streams each use the room at their admission. Non-stream responses have admission checks but no cutoff.
A stream that stops early, by a cutoff, a client disconnect or a provider failure, costs the input usage that the provider reported and at least the reserved output ([ADR 0039](adr/0039-early-stop-charge.md)). Without a reported input usage, it costs at least the reservation. See [limits](limits.md#reserve-and-settle) for the rules and the overspend bound.

To let a task finish near the budget, add a `downgrade` to the tenant. Then Tollgate sends requests to a cheaper model instead of status 402.
See [model downgrade](limits.md#model-downgrade). The usage event has `downgraded_to`, and the response has `x-tollgate-downgraded-to`.

The admin API and dashboard show spend, mean request cost, requests left, and minutes left at the observed spend rate.
These projections use retained usage events. They are estimates, not the authoritative limit-store counters.
An index with incomplete history can show less spend than the enforced budget.

## Runaway agent detection

An agent can send the same failed tool use again and again, for example a test command that fails with the same error.
Each repeat is a successful provider request that costs money. Tollgate stops such a runaway agent before the budget is spent ([ADR 0034](adr/0034-runaway-agents.md)).

The detection is on by default:

```yaml
runaway:
  mode: hard
  repeats: 5
  turns: 10
```

Before the limit check, Tollgate reads the last `turns` tool turns of the conversation in the request.
A tool turn is an assistant message with one or more tool uses. Tollgate does not keep the conversation.
If a failed tool use of the latest tool turn is in `repeats` or more of these turns, Tollgate stops the agent.

Two failed tool uses match if all of these are the same:

- The tool name.
- The input, after JSON canonicalization. The order of the members and white space do not matter.
- The result, after masking. For the Anthropic API, Tollgate masks all digits. For the OpenAI APIs, it masks only durations, times, dates, addresses and process IDs, so a changing percentage or count makes two results different.

If the agent changes the code and the error changes, the tool use does not match. That is progress, not a loop.
For the Anthropic API, a tool use failed if its `tool_result` has `is_error: true`.
The OpenAI APIs have no such flag, so Tollgate reads the result ([ADR 0040](adr/0040-runaway-openai.md)):

- A reported exit code decides, for example `Exit code: 1`, `exit status 2` or `"exit_code": 1`. A code other than 0 is a failure, and 0 is a success.
- Without an exit code, common error output is a failure, for example a line that starts with `error:` or `fatal:`, `--- FAIL`, a Python traceback, `command not found`, or a JSON result with a non-empty `error`.

A tool that succeeds, or a poll whose result changes, is not a runaway agent.
If the latest assistant message has no tool use, the agent is not in a loop, and Tollgate does not check the request.

Tollgate also checks OpenAI Responses API requests (`/v1/responses`), for example from Codex CLI. It reads the `input` items of the request. A tool turn is a run of model items, such as reasoning items and `function_call`, `custom_tool_call` or `local_shell_call` items, with no user message or tool result between them. The result of a call is the `function_call_output`, `custom_tool_call_output` or `local_shell_call_output` item with the same `call_id`.

In the `hard` mode, Tollgate refuses the request with status 422 and the error type `runaway_detected`, in the error format of the API.
The provider never sees the request. It reserves no money and uses no rate limit.
The Anthropic and OpenAI SDKs do not retry status 422, so the agent stops and shows the message:

```json
{
  "type": "error",
  "error": {
    "type": "runaway_detected",
    "message": "The agent of the session \"fix-tests\" repeats a failed tool use, so Tollgate stopped the request. The tool \"Bash\" failed with the same input and the same result in 5 of the last 5 tool turns. Tell the agent to use a different method, or correct the cause of the failure. Then send a changed request."
  }
}
```

Tollgate also writes a `runaway agent detected` warning with the tool name, `repeats` and `turns`, and counts the refusal in `tollgate_limit_rejections_total{kind="runaway"}`.
The access log has `denied_by: runaway`. Logs never contain the tool input or the result.

In the `soft` mode, Tollgate writes the same warning one time for each new repeat, and sends the request. Set `mode: off` to turn the detection off.

### Continue after a refusal

Goal: let a stopped agent continue with new instructions.

Prerequisite: Tollgate refused a request with `runaway_detected`.

1. Correct the cause of the failure, if you can. For example, install a missing tool.
2. Send a new message to the agent, for example "Run only TestX, with -v". In Claude Code, type the message at the prompt.

Result: Tollgate sends the changed request, because it has no new tool turn. If the agent then repeats the failed tool use again, Tollgate stops it again.

If Tollgate refuses each message, make sure that the client sends the new message in the request.
To start again without the failed turns, start a new conversation, or remove the turns, for example with `/rewind` in Claude Code.

Tollgate keeps its records of refusals in process memory, by tenant, session and tool use, for 24 hours after their last use.
Each copy of Tollgate has its own records. With several copies, you can need to send a changed request one time for each copy.
A restart clears the records, so the next request of a runaway agent gets one more refusal.

## Sticky routing

By default, the next request of a session prefers the target that last returned a successful response.
An open breaker, cooldown or upstream failure can still cause fallback. The fallback target becomes the preferred target.
This avoids an immediate return to a recovered primary with a cold prompt cache.

Each provider has a `cache_ttl`, default `5m`. Set it to the prompt cache lifetime used by that provider and your requests.
The sticky entry expires after that interval without a successful upstream response.
The entry shares the existing admission and settlement store calls. Redis needs no additional request-path round trip.

```yaml
providers:
  primary:
    kind: anthropic
    api_key: env:ANTHROPIC_API_KEY
    cache_ttl: 5m
```

The usage event records `target_switched` when the target differs from the previous session target.
`cache_loss_micro_usd` estimates an upper bound: input and cache-write cost minus their cost as cache reads.
It includes the new conversation turn, so it can exceed the actual loss. It is not an additional charge.
The first request has no prior target and therefore no measured switch loss.

## Cost reports

Prerequisite: a JSONL usage file from Tollgate.

1. Show costs and cache tokens per session:

   ```sh
   ./bin/tollgate report -file data/usage.jsonl -group-by session
   ```

2. Filter a tenant and time range:

   ```sh
   ./bin/tollgate report -file data/usage.jsonl -tenant personal -since 24h -group-by provider
   ```

3. Export the totals:

   ```sh
   ./bin/tollgate report -file data/usage.jsonl -format json
   ```

Result: the report shows request counts, fallbacks, target switches, token totals, cost and estimated cache loss.
If no events match, check the file path and filters. `-config` reads the usage path from the configuration instead.
Groups are `none`, `tenant`, `key`, `session`, `route`, `provider`, `hour` and `day`.
`-since` accepts RFC 3339 or a duration such as `24h` or `7d`.

## Exact response cache

The cache is off by default. Enable it on selected routes:

```yaml
response_cache:
  max_bytes: 64MiB
  max_entry_bytes: 1MiB
routes:
  - model: claude-sonnet-5-5
    api: anthropic
    targets: [{provider: primary}]
    response_cache: {enabled: true, ttl: 10m}
```

The key hashes the tenant, API, route, version headers and exact original body.
Responses never cross tenant boundaries. Redacted requests with different original values have different cache keys.
Complete successful responses, including streams, stay in process memory under an LRU size limit.
Errors, interrupted streams and bodies above the entry limit are not stored.

A hit returns the cached bytes, with `x-tollgate-cache: hit`, a new request ID and no upstream attempt.
It costs zero provider tokens and refunds its reservation. Admission checks still apply before cache access.
A hit can therefore be refused by a hard budget or rate limit.
A miss has `x-tollgate-cache: miss`; routes without the cache have `bypass`.
A cached stream replays its bytes without the original token delays.

Cached responses can contain personal data after restoration. They stay in memory until eviction or process exit.
Use the cache only where reuse of the same response is acceptable. It has no semantic matching or cross-request tool validation.

## Personal data redaction

Enable detectors per tenant:

```yaml
redact:
  kinds: [email, credit_card, ipv4, us_ssn]
  patterns:
    - name: EMPLOYEE_ID
      regex: 'EMP-[0-9]{6}'
```

Tollgate replaces matching JSON string values with placeholders such as `[EMAIL_1]` before the provider request.
It restores recognized placeholders in successful JSON responses and supported text events of Anthropic and OpenAI streams.
The mapping stays in memory for that request. Only the count enters the usage event.
The same value receives the same placeholder within the request. Detectors run in configuration order.

This is pattern-based masking. It does not identify all personal data or inspect binary image content.
Models can alter placeholders, which prevents restoration. Response bodies above 8 MiB pass through with placeholders.
Custom regular expressions must compile and must not match empty text. Names use capital letters, digits and underscores.

## Replay results

The repository includes a reproducible synthetic agent session, not a recording from a live provider or a private coding session.
The replay sends 40 growing conversations through Tollgate and two fake providers with simulated 5-minute prompt caches.
The deterministic session uses seed `2026`, an approximately 16 KiB system prompt and a 2–8 KiB tool result per turn.
Requests are 20 s apart on a simulated clock. Output is fixed. Prices come from the committed `claude-sonnet-5-5` table.

![Cost of the sticky routing replay](assets/sticky-replay.svg)

| Primary outage | Sticky | Cache-read tokens | Cache-write tokens | Attempts | Cost (USD) | Cache loss upper bound (USD) |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| None | On | 1,115,782 | 57,349 | 40 | 0.259856 | 0 |
| None | Off | 1,115,782 | 57,349 | 40 | 0.259856 | 0 |
| 100 s | On | 1,101,462 | 71,669 | 41 | 0.294224 | 0.036238 |
| 100 s | Off | 1,095,148 | 77,983 | 45 | 0.309377 | 0.053885 |
| 6 min | On | 1,101,462 | 71,669 | 41 | 0.294224 | 0.036238 |
| 6 min | Off | 1,061,422 | 111,709 | 58 | 0.390320 | 0.135931 |

Sticky routing has no cost benefit without an outage in this replay. It costs about 25% less during the 6 min outage.
These are simulator results, not live-provider savings or gateway overhead benchmarks.
The fake cache matches JSON message prefixes; it does not reproduce every provider cache rule.

Prerequisite: Go from `go.mod`.

1. Reproduce and update the results and SVG:

   ```sh
   make replay
   ```

2. To replay a recorded session, prepare a local JSONL file with one complete Anthropic request body per line.
   Use the model `claude-sonnet-5-5`, streaming output, and a stable initial prompt.

3. Run the same scenarios on that file:

   ```sh
   TOLLGATE_REPLAY_FILE=/path/to/session.jsonl go test ./internal/server -run '^TestStickyReplay$' -count=1 -v
   ```

Result: the test prints cache tokens and cost with sticky routing on and off. An external file does not replace committed results.
If committed results change, inspect the pricing and cache simulation, then update this table with the measured output.
A recorded real-agent session remains necessary for the original M6 recorded-session acceptance criterion.
