# ADR 0037: Give each key optional budgets, and fire spend alerts one time for each window

- Status: Accepted
- Date: 2026-11-29
- Supersedes: none

## Context

Budgets belong to a tenant ([ADR 0005](0005-budgets.md)). All keys of a tenant share them.
A team often gives one tenant to a group, and one key to each person, computer or agent. Then one key can use the full tenant budget, and the other keys get status 402.
Operators also want to know before a budget is used. Today they see a 402, a `soft budget exceeded` warning, or the session warning ratio of `sessions.warn_ratio`. None of these sends a message to a person, and none tells the month spend of a tenant at 50% or 80%.

## Decision

### Key budgets

Each entry in `keys` can have its own `budgets` list, with the same fields, windows and modes as the budgets of a tenant.
The `budget` package makes the counters of the key from the same code as the counters of the tenant. The key counters have the tenant in the Redis hash tag, so that one Lua script still touches one Redis Cluster slot:

- `tg:bud:{tenant}:key:<key>:month:<yyyy-mm>` for the month budget.
- `tg:bud:keysess:{tenant}:<key>:<session>` for the session budget.

A key ID has no `:`, so a key counter cannot have the name of a tenant counter.
One Admit call checks the tenant budgets first and then the key budgets. A request must fit in all of them, and a refused request changes no counter.
Settle, the stream cutoff, the downgrade, the store failure rules and the restore from the usage file apply to the key budgets as they do to the tenant budgets.
The 402 message and the `denied_by` field name the budget: `budget_month` and `budget_session` for the tenant, `key_budget_month` and `key_budget_session` for the key.
A configuration without key budgets makes the same counters and the same Admit calls as before.

### Spend alerts

A tenant and a key can have `alerts` with `at_ratios`, a list of parts of a budget limit, and an optional `webhook` with a `url` and a `secret` reference.
The ratios apply to each budget of their owner: the tenant alerts to the tenant budgets, and the key alerts to the key budgets.

After the settle step of a request, Tollgate calculates the spend of each budget: the spend that Admit returned, without the reservation of the request, plus its real cost.
For each ratio that the spend reached, Tollgate claims the alert in the limit store with `SET key 1 NX PX ttl` (the new `Claim` call of the store), where the key is `tg:alert:` and the counter key and the ratio.
The counter key has the window, so each month and each session has its own claims. The claim lives as long as the counter.
Only the request whose claim succeeds fires the alert: a `budget alert` warning in the log, a count in `tollgate_budget_alerts_total`, and a webhook request if the owner has a webhook.
Each copy also keeps its claims in its own memory, so that it asks Redis at most one time for each alert.

When a hard budget refuses a request, Tollgate checks the alerts of that budget as if its spend were at the limit, because the budget has no money for a normal request.
An alert at `1` then fires, also when a large reservation, not the spend, reached the limit.

A webhook request is a POST with a small JSON body. The `X-Tollgate-Timestamp` header has the Unix time, and `X-Tollgate-Signature` has `sha256=` and the hex HMAC-SHA256 of the timestamp, `.`, and the body, with the secret.
A bounded queue (256 alerts) and 4 workers send the requests in the background. Each attempt has a 5-second timeout. Tollgate makes at most 3 attempts, with a wait of 1 and 2 seconds, after a network error, a 5xx status or a 429 status. It does not follow redirects.
If the queue is full, Tollgate drops the webhook request, writes a warning and counts it in `tollgate_alert_webhooks_total{result="dropped"}`. The log line and the counter of the alert stay.

Tollgate also sets `tollgate_budget_spend_micro_usd` and `tollgate_budget_limit_micro_usd` for each month budget of a tenant or a key, so that operators can write alert rules in Prometheus.

## Alternatives

1. A separate budget package or store for keys. The counters, the reservation and the settlement would then have two copies of the same rules.
2. Make each key a tenant. The tenant then loses the shared month budget, the shared rate limits and the shared configuration of its keys.
3. Fire alerts at Admit. The spend at Admit includes the reservation, which is often much larger than the real cost, so alerts would fire early.
4. Compare the spend before and after the request, as `sessions.warn_ratio` does, with no claim. Two copies, or two parallel requests in one copy, can both see the crossing, and a request that fails to settle never fires the alert.
5. Only Prometheus alert rules. They need Prometheus and Alertmanager, and they cannot see session budgets, because a session label has no bound.
6. Send the webhook in the request goroutine. A slow receiver would then make responses slow.
7. A `secret_env` field with the name of an environment variable. The other secrets of the configuration use `env:NAME` or `file:/path` references ([ADR 0012](0012-secrets-and-supply-chain.md)), so the webhook uses the same `Secret` type.

## Consequences

- A team can give each key a share of the tenant budget. The tenant budget stays the upper bound.
- A request of a key with a budget adds one or two counters to the Admit and Settle scripts.
- Each alert fires one time for each window for all copies that share Redis. With the memory store, or if Redis fails at the claim, it fires one time for each copy.
- With the memory store, a restart forgets the claims. An alert can then fire again in the same window after the restart.
- A session alert claim ends 24 hours after the alert. A session that continues longer can fire the alert again.
- A webhook receiver can get the same alert more than one time after a retry. The `id` field is the same, so the receiver can drop the second one.
- The webhook URL is in the configuration file, and Tollgate never writes it to the log, because it can have a token.
- The spend gauges show the spend that each copy saw at its last request. With more than one copy, use `max` across the copies.
