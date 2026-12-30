# ADR 0043: Open breakers after repeated timeouts at low traffic

- Status: Accepted
- Date: 2026-12-30
- Supersedes: none; extends ADR 0023

## Context

The failure-ratio rule opens a breaker after 20 attempts and a failure ratio of 0.5 in the recent minute.
A provider that does not answer causes each attempt to wait for `first_token`, which defaults to 30 s.
With one agent or a few agents, a target cannot reach 20 attempts in 60 s.
The breaker stays closed, and each new request waits for the timeout before the fallback target answers.
At higher traffic, 20 requests wait before the breaker opens. After each open period, one test attempt waits.
A session with sticky routing already waits only one time, when it switches to the fallback target for `cache_ttl`.
The timeout rule gives a gain for new sessions, for routes without sticky routing, and for sessions that lose their target.

## Decision

Count timeout outcomes that cause a fallback, without a success between them.
A success resets the count. A neutral result or another failure does not reset the count.
Count a timeout only if it comes no more than 5 minutes after the previous counted timeout.
When the route has more than one target and the count reaches 2, open the breaker with the timeout cause.
The timeout cause is separate from the failure-ratio cause.
Only a connect timeout for any request, or a first-token timeout for a request that streams, is a timeout outcome.
A first-token timeout of a non-stream request, a total timeout, a timeout after the first byte, and a status error keep the old failure-ratio rule.
The failure-ratio rule does not change. `breaker.min_requests` still controls only the failure-ratio rule.
If a route has one target, a breaker that opened because of timeouts does not refuse its attempts.
Tollgate still sends the request to the target, and a success closes the breaker.
This rule applies also when the same target is in a route with more than one target.
A breaker that the failure-ratio rule opens still refuses attempts on a route with one target, as before.
After `breaker.open_for`, one test attempt can go to the target, as in ADR 0023.
A failed test attempt keeps the timeout cause of the open breaker, also when it fails with a status error.
A successful test closes the breaker and clears the cause.

## Alternatives

1. Open the breaker after one timeout. A short network problem then sends all traffic to another target, loses the prompt cache of the first target, and costs more.
2. Open the breaker after status errors too. Transient 5xx responses are common and must not keep a target out of service at low traffic.
3. Make the threshold a configuration option. Most users do not need a new option, and the default is safe for low traffic.
4. Skip the target without a breaker state. The breaker state metric and the logs would not show the state of the target.

## Consequences

- At low traffic, two consecutive timeouts within 5 minutes open the breaker when a fallback target exists.
- A route with one target keeps its old behavior and can still recover on the next request.
- A breaker that opens because of timeouts refuses attempts only on routes with more than one target.
- A connect timeout counts for any request. A first-token timeout counts only for a request that streams, so a slow non-stream response does not mark a healthy target as down.
- The `tollgate_breaker_state` metric and the breaker logs show the open state also for the timeout cause.
- A target that recovers during `open_for` can receive one test attempt after `open_for`. New sessions can use the fallback target until then.
- A switch to the fallback target can lose a warm prompt cache on the first target. Sticky routing keeps a session on the fallback target for `cache_ttl`.
- Each breaker and each Tollgate copy has its own consecutive timeout count.
- With `breaker.min_requests: 1`, the failure-ratio rule can still open a breaker after one timeout. That is the configured behavior of that rule.
