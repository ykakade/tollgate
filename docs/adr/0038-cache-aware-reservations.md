# ADR 0038: Price the input estimate with the cache ratio of the session

- Status: Accepted
- Date: 2026-11-29
- Supersedes: none; extends ADR 0003, ADR 0018 and ADR 0028

## Context

ADR 0018 reserves the input estimate of ADR 0003 at the full input price.
Coding agents send most of their context again in each turn, and the provider reads it from its prompt cache. A cache read costs about one tenth of the input price, or less.
In a measured `tollgate demo` session, a turn of 150,000 cached tokens reserved 0.341 USD and cost 0.015 USD. Eight parallel turns of one session with a 2 USD hard budget got three 402 responses, but the real spend of the five admitted turns was 0.075 USD.
The byte estimate also counts base64 image data as text. A 450 KB PNG gives 600 KB of base64 data and an estimate of 150,000 tokens. The providers count an image by its pixels. Claude models use at most about 4,784 tokens for one image.
The reservation goes into the counters in the atomic Admit call of the limit store (ADR 0004). The sticky routing entry of the session (ADR 0028) is read in the same call.

## Decision

1. After each successful request of a session, settle writes the cache ratio of the request into the sticky routing entry: the cache read tokens divided by the prompt tokens (input, cache read and cache write tokens), in permille. The ratio uses bits 40 to 49 of the entry value. The lower 40 bits keep the target of ADR 0028. A request without reported usage keeps the previous ratio.
2. A request with a session and a budget has a sticky routing entry, also if its route has one target. The entry has the `cache_ttl` of the target, so it expires when the provider cache expires.
3. Each budget of a request has an amount, the reservation with no cache reads, and a discount, the amount less the reservation if all input tokens are cache reads. Admit reads the ratio from the sticky routing entry and reserves `amount − discount × ratio / 1000`. The memory store and the Lua script of the Redis store use the same integer formula. Admit returns the reservation of each budget, and settle, the stream cutoff room and the session warning use it.
4. For a route with more than one target, the amount is the largest reservation of the targets with no cache reads, and the discount is that amount less the largest reservation with all input as cache reads. The reservation at each ratio then covers each target (ADR 0021).
5. A response without usage costs the larger of the reservation and the input estimate split with the same ratio: that part as cache reads, the rest as input tokens. The stream cutoff (ADR 0029) uses the same split before the provider reports the input usage.
6. The input estimate leaves out the bytes of base64 image data: an object with `"type": "base64"`, a `media_type` that starts with `image/` and a `data` string (the Messages API), or a `data:image/...;base64,` string (the OpenAI APIs). Each image counts as the smaller of its byte estimate and 4,800 tokens. Tollgate decodes the body for images only if it contains the text `base64`. A base64 PDF keeps its bytes in the estimate, because the provider reads its text.

The default of `reservation.output_tokens` stays 4,096, and the Claude Code example keeps 32,000.
With the cache ratio, the output part is most of the reservation of a cached turn. For the example, a turn of a 150,000-token cached Opus context reserves about 0.67 USD (0.03 USD of cache reads and 0.64 USD of output) instead of 1.24 USD. The 5 USD session budget admits 7 parallel turns instead of 3 (`TestClaudeCodeExampleParallelCachedTurns`), with no output overspend. A larger default would reserve output that most agent turns do not use, and refuse parallel turns again. A smaller example value would give up the output bound that the example documents.

## Alternatives

1. Read the ratio from a separate key, or in a second store call before Admit. This adds a Redis key or a round trip to each request, and the sticky routing entry already has the session and the cache lifetime.
2. Count cache writes as cached input for the next request. The second turn of a session would reserve less, but an agent that writes the cache and never reads it, for example with a time stamp before the cache breakpoint, would always reserve too little.
3. Keep a ratio in the memory of each copy. Copies without sticky traffic would not have it.
4. Count each image as a fixed number of tokens. A small image would then reserve more than its bytes.

## Consequences

- A session reserves its first request, and each request after the cache expires, at the full input price. From the second cached turn, it reserves the cost of the cache reads.
- The ratio is the ratio of the last request. If the next request reads less of the cache, for example after a change of the system prompt or a fallback to another target, it can cost more than its reservation. Settle corrects the spend, and the stream cutoff limits a stream to the room of its budget. The overspend bound of ADR 0018 gets a third part: the input tokens that the cache did not read as expected, at the input price less the cache read price.
- Concurrent requests read the same ratio.
- An entry of an older Tollgate has no ratio, so its session reserves at the full input price. An older Tollgate does not find the target of an entry with a ratio, so in a rolling upgrade some requests can lose sticky routing once.
- Image requests reserve at most 4,800 tokens for each image. A provider that counts an image at more tokens can cost more than the reservation.
