# ADR 0041: Invariants

- Status: Accepted
- Date: 2026-11-29
- Supersedes: none

## Context

An admission takes estimated spend from each applicable tenant and key budget.
Later work can replace that estimate, stop the stream, or replay the charge at
startup. The checks below describe the contract at each step, including the
cases in which the guarantees depend on the store, the clock, or the provider.

## Decision

Check the real code with bounded exhaustive tests and reference models. Use
written arguments for properties that depend on the operating environment.

| Invariant | Check | Result |
| --- | --- | --- |
| Admission checks rates, then tenant and key budgets. Denial leaves live counters unchanged. In a live counter, spend is settled charges plus open reservations. | Exhaustive `TestReservationInterleavingsInvariant` enumerates all 19,440 orderings with outcomes of three requests, including releases and crashes, for each of 24 limits and cache ratios. Memory checks every path. Real Redis checks one path in 15. Store models also check rate decisions and settlement buckets. | Holds in the checked domain. |
| A hard counter stays at or below its limit plus the sum of positive differences between actual charges and reservations in that counter's lifetime. | Exhaustive store interleavings and the argument below. | Holds while the counter stays live and the operations succeed once. |
| The handler attempts one settlement for each known successful admission, including on disconnect. A completed release contributes zero to spend. | Written defer argument, `TestOneSettlementPerAdmittedRequestInvariant`, and panic and early-EOF regressions. | Holds for the checked handler exits after closing the panic gap. Crashes and ambiguous store outcomes are outside the handler guarantee. |
| The sticky cache ratio reduces the reservation monotonically. The combined estimate covers each target estimate at every ratio. | Exhaustive `TestReserveInvariant`, `TestStickyValueInvariant`, and `TestReservationCoversTargetsInvariant`. The last test checks pairs of endpoint costs up to 8 at all 1,001 ratios. Written rounding argument below. | Holds for estimates. An actual charge can exceed its reservation as described in ADRs 0018, 0038 and 0039. |
| Settle charges complete usage as reported. If only input is known, it prices the exact input and the larger of received and reserved output. Without input usage it keeps the larger of estimated cost and reservation. | Exhaustive `TestChargeRulesInvariant` over small input, cache read, cache write and output counts. HTTP timeout and clean EOF regressions check the classification of Messages streams. | Holds in the checked domain after fixing input-only EOF. |
| Memory and Redis implement the same counter and claim transitions for the same valid operations away from cross-clock expiry boundaries. | Model-based `TestMemoryMatchesModelInvariant` (400 seeds, 150 steps each) and `TestRedisMatchesModelInvariant` (60 seeds, 120 steps each), plus the zero-delta case. Memory advances virtual time. Redis uses real time and checks which operation set each tested TTL. | Holds in the checked domain after fixing zero-delta budget settlement. |
| Replay preserves durable charges in the current UTC month, for the tenant and its configured key budgets, when store settlements and events agree. | `TestRestartUsesAdmissionMonthInvariant` runs an HTTP request through admission, settlement, JSONL write, read and restore to a new store. Existing usage tests check old events and damaged lines. Written argument below. | Holds after fixing the admission month mismatch. General equality after crash or across session expiration is outside the replay contract. |
| A month changes at midnight UTC on day one regardless of local offset or DST. Session duration is 24 elapsed hours. | Exhaustive `TestMonthRolloverInvariant` samples every hour within one day on either side of 24 UTC month boundaries, and checks each sample and the preceding nanosecond in five time zones. | Holds for generated period keys and lifetimes. |
| At most one replica wins the claim for a threshold during its lifetime in healthy shared Redis. | Written atomic `SET NX PX` argument, model-based claims and existing concurrent `TestAlertFiresOnceAcrossCopies`. | Holds for a fresh claim lifetime. Failover, session claim expiration and webhook retries follow the documented exceptions. |
| Spend gauges show the last request's view. An active stream adds one to the in-process gauge and removes it on exit. | Written gauge argument and panic regression. | Last-view semantics hold. Equality with live spend is not guaranteed. Active stream cleanup now holds on panic. |
| Valid prices and charge arithmetic give nonnegative micro-USD without cost overflow. | Written bounds and existing pricing tests. | Holds for validated price tables. |
| For valid streams with cumulative usage, bytes or irrelevant events do not reset usage. Splitting the wire representation does not change the parse. | Exhaustive `TestStreamUsageChunkBoundariesInvariant` checks every one-cut split of each event and byte-at-a-time writes, including CRLF and UTF-8 splits, across Messages, Chat Completions and Responses. Written monotonicity argument below. | Holds for protocol-conforming counts in the tested fixtures. The final reported usage and the running byte estimate are distinct. |
| Sticky selection changes only the initial target order. A plan skips blocked targets, retries the same target at most once, and cannot exceed the attempt cap. A committed response or canceled client cannot retry. The breaker allows one live half-open probe. | Exhaustive `TestStickyFailoverOrderInvariant` over three targets, every blocked subset, attempt caps 1–6 and six actions per sequence. Exhaustive `TestCommittedAndCanceledAttemptsNeverRetryInvariant` and the breaker lock/generation argument. Panic regression exercises the real relay. | Holds in the checked domain after fixing probe cleanup. |
| A runaway finding comes from a failed tool use of the latest tool turn, counted in at most the configured number of tool turns. Identical refused requests remain refused while the record is live. | Exhaustive `TestRunawayRepeatWindowInvariant` covers 1,024 Messages histories and five windows. Written guard argument and existing OpenAI/Responses tests. | Holds in the checked domain. OpenAI classifies failures heuristically and records are process-local and bounded. |
| The exact response cache enforces byte limits, entry limits, LRU and TTL. A hit uses the original tenant-scoped request key and pays zero upstream cost after admission. | Model-based `TestCacheMatchesModelInvariant` (16 seeds, 1,000 steps each), existing key and hit tests, and the input-only EOF regression. | Holds in the checked domain. An input-only Messages stream is no longer cacheable. |
| For recognized redaction matches in the tested JSON strings, the map is request-local, repeated values get the same placeholder, and adding a suffix preserves the masked prefix. Recognized placeholders round-trip in supported response fields. | Exhaustive `TestRedactionRoundTripAndPrefixInvariant` over a small email/plain/escaped-string alphabet, written mapping argument and existing streaming restoration tests. | Holds within the checked domain. Literal placeholder spellings, pattern overlap and unsupported or oversized response fields limit what can be restored. |

### Arguments and limits

- **Budget accounting.** The memory mutex and the Redis script linearize the
  store operations. A successful Admit adds the returned reservations only
  after all hard checks pass. Settle changes a counter by charge minus
  reservation. With a live counter and one settlement per admission, a
  release cannot clip unrelated spend at zero because its reservation is
  still included. Inductively, an admission restores the hard bound at that
  step and only a positive settlement delta can raise it afterwards. A
  crash leaves an unsettled reservation in Redis until expiry. The
  conservation argument assumes an epoch with no expiry between Admit and
  Settle. The store has no reservation identity to isolate a late settlement
  from a newly created counter with the same session key.
- **Exactly once.** Admission owns a confirmed reservation until the handler
  receives it and installs its settlement defer. A panic before the transfer
  releases it within admission. After transfer, success, error, cancellation
  and panic all unwind through the same defer. The settlement context has a
  two-second timeout and is detached from request cancellation. The store
  operations themselves have no idempotency token, so a lost Redis reply,
  a retry after an ambiguous outcome, or process death falls outside this
  guarantee.
- **Reservation interpolation.** The maximum full price and maximum cached
  price dominate the corresponding endpoints for every target. A convex
  combination preserves that order, and rounding up preserves it too.
  Validated per-component price and token bounds limit a charge to
  `5 × 10^12` micro-USD. A reservation discount times a ratio of at most
  1,000 is below `2^53`. Packed sticky values use 50 bits. The model does not
  establish equivalence for unbounded accumulated counters, arbitrary
  integer inputs, submillisecond TTLs, clock skew, or store errors.
- **Time and replay.** Month keys use the UTC instant at admission and the
  same key at settlement. A usage event records `budget_month` if that
  differs from the month of the request timestamp. Old events still use
  their UTC timestamp. JSONL cannot recover dropped or unwritten events,
  failed settlements, or old rows whose attribution was already ambiguous.
  ADR 0019 deliberately sums all events of an eligible session ID. Reusing
  an ID after a 24-hour idle gap can therefore restore older spend that the
  live session counter expired. Session eligibility also uses event
  timestamps, whereas live lifetimes follow counter writes. Exact session
  replay would require a different recovery contract.
- **Alerts and gauges.** A monthly claim key includes the UTC month, the
  budget owner and the ratio. Redis can set the same live key once. Session
  claims expire 24 hours after the claim. The local cache, memory restarts,
  store failure and webhook retry rules are those of ADR 0037. The spend
  gauge is assigned the admission snapshot minus this request's
  reservation plus its charge, so another request can settle between the
  snapshot and the assignment. For example, two reservations of 50 which
  both settle at 10 leave store spend 20. The later admission's snapshot was
  100 and its update may leave the gauge at 60. The limit gauge is set from
  configuration.
- **Prices and usage.** Each of at most five cost terms multiplies a
  nonnegative token count clamped to `10^9` by a validated price of at
  most `10^9`. Their sum plus the rounding term fits in an `int64`.
  Messages usage merges cumulative fields as they arrive, and OpenAI
  streams normally report one terminal snapshot. Measured output bytes
  accumulate, and running output takes the maximum of reported output
  tokens and the byte estimate. The meters accept later reported values,
  so monotonicity relies on the provider's cumulative-count contract.
- **Routing, cache and agent state.** The breaker mutex protects one
  half-open probe, and a ticket generation prevents late outcomes from
  changing a new state. The attempt cap and retry budget both apply in
  addition to target order. Cache keys incorporate the tenant, API, route,
  version/beta headers and exact original request body, subject to hash
  collision resistance. Runaway updates for one live refusal record are
  serialized by the guard mutex. The record keeps the position and digest
  of the refused request, so a changed request at the same position can
  resume and an identical refused request remains blocked. Redaction
  numbers matches at first use and stores each mapping on the exchange.
  Consequently a known request-local placeholder can be restored without
  consulting another request.

## Alternatives

1. Assert global equality of the stores across clock, network and crash
   boundaries. That would require stronger guarantees than the stores and
   the usage queue expose.
2. Enumerate all schedules against Redis. Sample schedules and use a real
   Redis model check to keep the test within the per-package time budget.

## Consequences

Every reproduced defect fixed here has a preceding failing test commit.
The checks require no new dependencies. Set `TOLLGATE_TEST_REDIS_URL` to
run the Redis cases, and use `-short` to omit the Redis interleaving sweep.

| Counterexample | Failing test commit | Fix commit |
| --- | --- | --- |
| Memory refreshed the counter lifetime for a zero-delta budget settlement, unlike Redis. | `1a17d43` | `194f778` |
| Replay attributed a charge to request start rather than the admission month. | `5b1be82` | `a77056e` |
| A panic while preparing admission headers left a reservation in the store. | `3408c58` | `01253bb` |
| Clean EOF after only `message_start` undercharged reserved output and let the truncated response into the exact cache. | `859968e` | `e408cb6` |
| A downstream panic during streaming stranded a half-open probe and a positive active-stream gauge. | `3227b9b` | `731af85` |
