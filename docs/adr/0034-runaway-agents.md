# ADR 0034: Stop agents that repeat a failed tool use, from the conversation in the request

- Status: Accepted
- Date: 2026-11-28
- Supersedes: none

## Context

An agent can repeat the same failed tool use many times, for example a test command that fails with the same error. Each repeat is a successful request to the provider, so each repeat costs money, and the conversation gets longer each time. A budget stops the agent only after it spent the money.

Tollgate sees each request of the agent. Each request holds the full conversation, so the body shows the recent tool uses and their results. The Anthropic API marks a failed tool result with `is_error: true`. The OpenAI Chat Completions API has no such flag.

Requests that fail at the provider cost no money. Retries, fallback, and circuit breakers already control them (ADR 0021, ADR 0023).

## Decision

Before the limit check, read the last `runaway.turns` tool turns of the conversation. A tool turn is an assistant message with one or more tool uses. Two failed tool uses match if they have the same tool name, the same input after JSON canonicalization, and the same result after Tollgate masks the digits. If a failed tool use of the latest tool turn is in `runaway.repeats` or more of these turns, the agent is a runaway agent. For the OpenAI API, each tool use with a result counts as a failure. Then only the same input with the same result matches.

In the `hard` mode, refuse the request with status 422 and the error type `runaway_detected`, in the format of the API. Write a warning to the log, and count the refusal in `tollgate_limit_rejections_total{kind="runaway"}`. In the `soft` mode, only write the warning. The default is `hard`, with 5 repeats in 10 tool turns.

Keep a record of each refusal in process memory, by tenant, session and failed tool use. Refuse the same request again. Send a changed request that has no new tool turn, so that a person can tell the agent what to do. Refuse each new repeat. The record expires 24 hours after its last use, and the process keeps at most 10,000 records.

## Alternatives

1. Count repeated requests that fail at the provider, in a time window. These requests cost no money, and retries and breakers already control them.
2. Keep the counters in the limit store. The conversation already holds the history, so the count needs no state. Only the refusal records need state, and they need no Redis round trip.
3. Compare the tool use only, without its result. An agent that changes the code and runs the same test again makes progress. Its error changes, so it must not match.
4. Compare the result without masked digits. Durations, time stamps, and process IDs then make each error different, and the detection never starts.
5. Refuse the request until the conversation changes, with no records. A person then cannot continue the conversation with a new message, because the failed turns stay in it.

## Consequences

- A refused request reserves no money and uses no rate limit. The provider never sees it.
- Status 422 is not a status that the Anthropic and OpenAI SDKs retry, so the agent stops and shows the message.
- Each copy of Tollgate keeps its own refusal records, like the breakers. With several copies, a person can need to send a changed request one time for each copy.
- A restart clears the records. The next request of a runaway agent then gets one more refusal.
- An agent that polls a tool with the OpenAI API, and gets the same result each time, can match. Set `runaway.mode: soft` or `off` for such tenants.
- The scan reads the messages that Decode found in its one pass over the body. It decodes only messages that contain a tool marker, from the end of the conversation.
