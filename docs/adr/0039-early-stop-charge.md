# ADR 0039: Charge the exact input of a stream that stops early

- Status: Accepted
- Date: 2026-11-29
- Supersedes: none; extends ADR 0005, ADR 0018 and ADR 0029

## Context

A response that stops after its first byte has no final usage: the client disconnected, the provider failed, or the budget cutoff of ADR 0029 stopped it. The provider can charge for output that Tollgate did not receive.
Until now, such a request cost the larger of its reservation and the cost of the usage that Tollgate received. The reservation prices the input estimate, and that is a poor guess when the provider already reported the input.
A Messages API stream reports the exact input, cache read and cache write tokens in its `message_start` event, before the first output token. When a person presses Esc in Claude Code, the stream stops after `message_start`. In `tollgate demo`, such a stream of a 150,000-token cached context cost 0.341 USD, the reservation at the full input price. The input and cache usage that the provider reported cost 0.015 USD.
The usage file, the dashboard and `tollgate report` show the same overcharge, and the budget counts it.
The Chat Completions and Responses streams report usage only in their last chunk or event, so a stopped stream of these APIs has no input usage.
The meters count the output of a stream only for the budget cutoff.

## Decision

Settle charges a request by what the provider reported:

| The provider reported | Charge |
| --- | --- |
| The full usage | The cost of the usage. |
| The input usage, but the response stopped before the final output usage | The cost of the reported input, cache read and cache write tokens, and of the larger of the received output and the reserved output tokens, at the output price. |
| No input usage | The larger of the reservation (at the cache ratio of ADR 0038) and the cost of the input estimate and the received output. |

The received output is the larger of the reported output tokens and an estimate from the bytes of the output deltas (provider.BytesPerToken). The stream meters now count these bytes for each successful metered stream, not only for streams with a budget cutoff.
The usage event keeps the usage that the provider reported. Its `cost_micro_usd` is the charge.
A budget cutoff of ADR 0029 uses the same rules. It still has `usage_estimated: true`, because its output is an estimate.

## Alternatives

1. Keep the larger of the reservation and the received usage. This charges the input estimate at the input price, also when the provider reported a cache read.
2. Charge only the received usage. The provider can generate output after the stop and charge for it, so the spend would be too low, and a hard budget could go over its limit.
3. Charge the full `max_tokens` of the output. This is the largest possible charge, but agents send `max_tokens` of 32,000 or more and stop after a small part of it.

## Consequences

- A Claude Code turn that a person stops costs about the cache reads of its context and the reserved output. In the demo, 0.056 USD instead of 0.341 USD.
- If the provider generates more output after the stop than the reserved output and the received output, the spend is too low by that output. With the default `reservation.output_tokens` of 4,096, the provider would have to generate more than 4,096 tokens after the stop for that.
- A long stream that stops early costs at least the output that Tollgate received, also when that is more than the reservation. Before, a stream that stopped early cost the reservation, also after more output.
- Each stream meter decodes each output delta event to count its text. The cutoff did this before, so the cost per event is the same as for a stream with a hard budget.
- A stopped Chat Completions or Responses stream still has an estimated input.
