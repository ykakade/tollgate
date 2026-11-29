# ADR 0040: Guess OpenAI tool failures from the result, and check Responses API requests

- Status: Accepted
- Date: 2026-11-29
- Supersedes: none; extends ADR 0034 and ADR 0036

## Context

ADR 0034 stops an agent that repeats the same failed tool use. The Anthropic API marks a failed tool result with `is_error: true`. The OpenAI APIs have no such flag, so for the Chat Completions API each tool use with a result counted as failed, and only the same input with the same result matched.
Two problems follow, and the detection is on by default in the `hard` mode:

1. An agent that polls a tool and gets the same successful result, for example "build queued", was refused with status 422.
2. The masking of ADR 0034 replaces each run of digits with one `0`. A poll whose result changes, for example "build 37% done" and then "build 82% done", gave the same result, so it matched too.

Also, the detection did not read Responses API requests (ADR 0036). Codex CLI sends only Responses API requests, so the detection was off for Codex CLI.
A Responses API request has no `messages`. Its `input` array holds the conversation as items: messages, `reasoning` items, tool calls (`function_call`, `custom_tool_call` and `local_shell_call`) and tool results (`function_call_output`, `custom_tool_call_output` and `local_shell_call_output`), with a `call_id` that joins a call and its result. Codex CLI reports the exit code of a shell command in the result, for example `Exit code: 1` or `"exit_code": 1`.

## Decision

For the Chat Completions and Responses APIs, a tool use failed if its result text shows a failure:

1. A reported exit code decides: `Exit code: 1`, `exit status 2`, `exited with code 1`, `returncode=1` or `"exit_code": 1`. A code other than 0 is a failure, and 0 is a success.
2. Without an exit code, common error output is a failure: a line that starts with `error:`, `fatal:` or `panic:` (also after a file position, and as `error[E0425]:`), `error TS2322`, a Python, Java or JavaScript error such as `NameError:`, a Python traceback, `--- FAIL` and `FAIL` of Go tests, `FAILED` of pytest, `*** [all] Error 2` of make, `npm ERR!`, `command not found`, `No such file or directory`, `Permission denied`, and a JSON result with a non-empty `error`, `"is_error": true`, `"success": false` or `"ok": false`.
3. A result longer than 128 KiB is read only in its first and last 64 KiB.

For these APIs, Tollgate masks only the values that change between two runs of the same failure: durations, clock times, dates, hexadecimal addresses and process IDs. Other numbers, such as a percentage or a count of failed tests, stay. The Anthropic API keeps the masking of all digits, because `is_error` marks the failure.

For a Responses API request, Tollgate reads the `input` items that Decode found in its one pass over the body. A tool turn is a run of model items (reasoning items, assistant messages and tool calls) with no user message or tool result between them, and with one or more tool calls. The rules of ADR 0034 then apply: the window, the repeat limit, the match of the tool name, the canonical input and the masked result, the refusal records and the continue rules. The tool name of a `local_shell_call` is `local_shell`. Its input is its `action`.

## Alternatives

1. Keep each OpenAI result as a failure, and recommend the `soft` mode for OpenAI routes. The default then refuses work that makes progress.
2. Remove the masking for the OpenAI APIs. Durations and time stamps then make each error different, for example `--- FAIL: TestX (0.01s)` and `(0.02s)`, and the detection seldom starts.
3. Ask the client for a failure flag. The APIs have none, and Tollgate does not change the request format (ADR 0002).

## Consequences

- An OpenAI agent that polls a tool with a successful or a changing result is not refused.
- A failure that the patterns do not know, for example a tool that writes only "something went wrong", is not detected for the OpenAI APIs. A result that has error text but is not a failure, for example a file with a line that starts with `error:`, can count as a failure. It still needs the same input and the same result in `runaway.repeats` turns.
- The detection is on for Codex CLI. A person continues after a refusal with a new message, as with Claude Code.
- The scan of OpenAI results runs regular expressions on the results of the scanned tool turns. Their size bounds the time.
