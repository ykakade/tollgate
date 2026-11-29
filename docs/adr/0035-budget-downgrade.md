# ADR 0035: Downgrade the model near a budget limit, as an opt-in for each tenant

- Status: Accepted
- Date: 2026-11-28
- Supersedes: none

## Context

A hard budget refuses a request with status 402 when the budget has no money for its reservation ([ADR 0005](0005-budgets.md)).
An agent task that gets a 402 stops before it is complete. The money that the task used before the 402 can then have no result.
Many tasks can finish with a cheaper model, for example `claude-sonnet-5-5` instead of `claude-opus-5-5`.
Some operators prefer a cheaper answer to no answer. Other operators prefer the 402, because the model of the task must not change.

## Decision

Each tenant can have a `downgrade` with an `at_ratio` and a map of route models to cheaper route models. It is off by default.
For a request to a metered endpoint with a model in the map, Tollgate uses the cheaper route in two cases:

1. Admit allows the request, and the spend of a budget, with the reservation of the request, is at `at_ratio` of its limit or more.
   The reservation of the requested model stays in the counters, because Admit already added it. Settle replaces it with the real cost of the cheaper model.
2. A hard budget refuses the request. A refused Admit changes no counter, so Tollgate calls Admit again with the estimate of the cheaper route.
   If the second Admit allows the request, the request uses the cheaper route. Else, the client gets the 402 of the first Admit.

The map holds route models, not provider models. The cheaper route keeps its own targets, fallback, timeouts, prices and response cache.
Tollgate applies one step only, and the configuration check requires that the tenant can use both models with the same API.
The response has the `x-tollgate-downgraded-to` header. The access log, the usage event and the span have `downgraded_to`.
Tollgate writes a `budget downgrade` warning and increments `tollgate_budget_downgrades_total`.

## Alternatives

1. Downgrade for all tenants when a budget is near its limit. This changes the model without the consent of the operator, so it is opt-in.
2. Map provider models to cheaper provider models inside one route. Then the targets of a route can have different API formats and prices, and the fallback order is not clear.
3. Read the spend before Admit to choose the route. The store has no read call, and a read and a separate Admit can race with parallel requests.
4. Downgrade step by step until a model fits. This makes more store round trips for each request, and the result is hard to predict. One step is enough for the common case.

## Consequences

- A tenant with a downgrade can finish tasks near its budget, with a cheaper model.
- Requests near the limit reserve the cost of the requested model until they settle. A budget can then refuse parallel requests a little earlier than necessary.
- A request in the second case makes two store round trips.
- The cheaper model has no prompt cache for the session, so the first downgraded request can cost more input.
- Clients see the change in `x-tollgate-downgraded-to` and `x-tollgate-model`. The response body names the model of the provider.
