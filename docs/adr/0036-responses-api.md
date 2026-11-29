# ADR 0036: Serve the OpenAI Responses API on the openai routes

- Status: Accepted
- Date: 2026-11-28
- Supersedes: none

## Context

Codex CLI and other new OpenAI clients send `POST /v1/responses`, not `/v1/chat/completions`. Codex CLI always streams, and it has no Chat Completions mode.
The Responses API is a different wire format from the Chat Completions API. The body has `input` and `instructions` in place of `messages`, and `max_output_tokens` in place of `max_tokens`.
A Responses stream has named events. The last event, `response.completed`, `response.incomplete` or `response.failed`, holds the response object with its usage. The API refuses `stream_options.include_usage`.
The usage counts cached tokens as part of `input_tokens`, as the Chat Completions API does with `prompt_tokens`.
Codex CLI sets `prompt_cache_key` to the ID of its conversation. Its first input item with the role `user` holds project instructions that are the same for all conversations in one directory.

## Decision

Tollgate accepts `POST /v1/responses` and sends it to the targets of the route with `api: openai` and the model of the request. The body goes upstream without changes, except for the model name (ADR 0002, ADR 0017).
Tollgate does not add `stream_options` to a Responses request.
A Responses meter reads the usage of the response object in the last stream event or in the body. `input_tokens` minus the cached tokens are the input tokens, and the cached tokens are cache reads.
The reservation uses `max_output_tokens` as the output limit of the request (ADR 0018).
For the stream budget cutoff (ADR 0029), the meter counts the bytes of each event with a `delta` text.
If a stream fails after its first byte, Tollgate ends it with a `response.failed` event with the code `server_error` and a Tollgate message (ADR 0007).
For a session ID without `x-tollgate-session`, Tollgate hashes `prompt_cache_key` if the body has one. Otherwise it hashes `instructions` and the input items through the first item with the role `user`, or the input text (ADR 0027).
Redaction restores placeholders that two output text, refusal, reasoning or reasoning summary deltas split (ADR 0031). The response cache keys of the two OpenAI endpoints are different (ADR 0030).
Tollgate proxies only `POST /v1/responses`. It does not proxy the other Responses endpoints, such as `GET /v1/responses/{id}`, `/v1/responses/compact` or WebSocket mode.

## Alternatives

1. Add a new route API, such as `openai_responses`. Then each model needs two routes for clients that use both OpenAI APIs, with the same targets and prices. The provider kinds are the same, so a new API value gives no new check.
2. Translate Responses requests to Chat Completions requests. This loses reasoning items, encrypted reasoning content and built-in tools, and it is against ADR 0002.
3. Hash the input prefix also when the body has `prompt_cache_key`. For Codex CLI, two conversations in one directory then get one session ID and share one session budget.

## Consequences

- Codex CLI works with a custom model provider that has `wire_api = "responses"` and a Tollgate base URL. Its spend counts against the month and session budgets.
- One `openai` route serves both OpenAI endpoints. Each target of the route must support `/v1/responses`. OpenAI does. For other OpenAI-format servers, such as Ollama, read the server documentation.
- The Responses API keeps state with `previous_response_id` and `store`. Tollgate does not know which provider keeps a stored response. A fallback to a target with a different account can fail with a provider error, and the input tokens of the earlier responses are not in the input estimate. Codex CLI sends `store: false` and the full input, so it does not have this problem.
- A background response (`background: true`) has no usage in its first response. Tollgate charges the reservation and does not proxy the later requests that read the result.
- Chat Completions bodies keep the session hash of ADR 0027, also if they have `prompt_cache_key`.
