# Claude Code example

This example sends the requests of Claude Code through Tollgate.

Prerequisites:

- Tollgate. See [Build from source](../../docs/quickstart.md#build-from-source).
- Claude Code.
- An Anthropic API key.

1. Copy `tollgate.yaml` from this directory to your working directory.
2. Make a key for Claude Code:

   ```sh
   tollgate keys create -id laptop
   ```

3. Add the two lines that the command shows to the `keys` list in `tollgate.yaml`.
4. Set your Anthropic API key, and start Tollgate:

   ```sh
   export ANTHROPIC_API_KEY=<your Anthropic API key>
   tollgate serve -config tollgate.yaml
   ```

5. In a different terminal, start Claude Code with the Tollgate address and the Tollgate key:

   ```sh
   export ANTHROPIC_BASE_URL=http://127.0.0.1:8080
   export ANTHROPIC_AUTH_TOKEN=<your Tollgate key>
   export ANTHROPIC_CUSTOM_HEADERS="x-tollgate-session: my-task"
   claude
   ```

   The third line is optional. It gives all requests from this shell one session ID, so that the session budget applies.

   To do this step with one command, and to see the budgets in Claude Code, use `tollgate claude`. See [Show the budget in Claude Code](#show-the-budget-in-claude-code).

Result: Claude Code works as usual. Tollgate writes one log line for each request, with the tokens and the cost of the request. The file `data/usage.jsonl` gets one line for each request.

The example sets `reservation.output_tokens` to 32,000, the `max_tokens` that Claude Code sends. Each request reserves its full output before it goes to Anthropic. Then the output of a response cannot take the spend over a hard budget. Only an error in the input estimate can add a small overspend. If you set `CLAUDE_CODE_MAX_OUTPUT_TOKENS`, set `reservation.output_tokens` to the same value. See [worst-case overspend](../../docs/limits.md#worst-case-overspend).

The input part of the reservation uses the cache ratio of the session. A turn of a 150,000-token context that Anthropic has in its prompt cache reserves about 0.67 USD with `claude-opus-5-5`: 0.03 USD of cache reads and 0.64 USD of output. The 5 USD session budget then admits 7 parallel turns, for example of subagents. See [cache-aware reservations](../../docs/limits.md#cache-aware-reservations).

If the month budget or the session budget has no money left, Claude Code shows an error with the type `budget_exceeded`. To continue, increase `limit_usd`, or start a new session with a new value of `x-tollgate-session`. Then restart Tollgate if you changed the file.

If Claude Code shows `The key cannot use the model`, read the model name in the message. Add a route for that model, and add the model to the `models` list of the tenant. Then restart Tollgate.

If Claude Code shows `The API key is not valid`, make sure that `ANTHROPIC_AUTH_TOKEN` is the key that starts with `tg_`, not your Anthropic API key.

## Show the budget in Claude Code

Goal: Start Claude Code through Tollgate with one command, and show the money left in the budgets in the Claude Code status line.

Prerequisites: Tollgate runs with this configuration. You have a Tollgate key.

1. Set your Tollgate key:

   ```sh
   export TOLLGATE_KEY=<your Tollgate key>
   ```

2. Start Claude Code:

   ```sh
   tollgate claude
   ```

   To give arguments to Claude Code, put them after `--`. For example: `tollgate claude -- --model claude-sonnet-5-5`.

Result: Claude Code starts, and sends its requests through Tollgate. All requests of the run have one new session ID, so the session budget applies. The status line shows the model and the money left:

```text
Opus 5.5 | session $3.42 left of $5.00 | month $41.10 left of $50.00
```

A budget is yellow when its spend gets to `sessions.warn_ratio`, and red when it has no money left. When Claude Code stops, the command shows the session ID. To continue with the same session budget, run `tollgate claude -session <ID>`.

If the command shows `Tollgate does not answer`, start `tollgate serve`, or give the gateway address with `-url`.
If the status line shows `no request in this session yet`, send a prompt. If the configuration has more than one tenant, the status line finds the tenant from the first request.
If the status line shows `set TOLLGATE_ADMIN_TOKEN`, the admin port has an `admin_token`. Set `TOLLGATE_ADMIN_TOKEN` to the token, and start the command again.

| Flag | What it does |
| --- | --- |
| `-url` | Address of the gateway. The default is `http://127.0.0.1:8080`. |
| `-admin-url` | Address of the admin API, for the status line. The default is `http://127.0.0.1:9090`. |
| `-session` | Session ID. The default is a new ID, for example `claude-3f9a0c41b2d7`. |
| `-claude` | Name or path of the Claude Code program. The default is `claude`. |
| `-statusline` | Set to `false` to keep your own status line. The default is `true`. |

The command changes the environment of Claude Code only, not of your shell:

- It sets `ANTHROPIC_BASE_URL`, and sets `ANTHROPIC_AUTH_TOKEN` to the Tollgate key.
- It adds the `x-tollgate-session` header to `ANTHROPIC_CUSTOM_HEADERS`. Your other custom headers stay.
- It removes `ANTHROPIC_API_KEY`, `CLAUDE_CODE_USE_BEDROCK`, `CLAUDE_CODE_USE_VERTEX` and `CLAUDE_CODE_USE_FOUNDRY`, because they send requests around Tollgate.
- It gives Claude Code a `--settings` argument with the status line. This replaces your `statusLine` setting for this run only. If you also give a `--settings` argument, use `-statusline=false`, and add the status line to your settings file.

If `TOLLGATE_KEY` is not set, the command uses `ANTHROPIC_AUTH_TOKEN` if it starts with `tg_`. The command does not accept the key as a flag, so that the key is not in the process list.

The status line shows the spend that this Tollgate process has in its admin API index. It does not read the counters of the limit store. With more than one Tollgate copy, or after the index removes old events, the status line can show more money than is left. See [data limits](../../docs/admin-api.md#data-limits). The gateway always uses the limit store for its decisions.

### Use the status line without the wrapper

Goal: Show the budgets in Claude Code when you start Claude Code yourself, as in step 5 above.

1. Add the status line to `~/.claude/settings.json`:

   ```json
   {
     "statusLine": {"type": "command", "command": "tollgate statusline"}
   }
   ```

2. Start Claude Code with `x-tollgate-session` in `ANTHROPIC_CUSTOM_HEADERS`, as in step 5.

Result: The status line finds the session ID in the `x-tollgate-session` header of `ANTHROPIC_CUSTOM_HEADERS`. It finds the admin API at `TOLLGATE_ADMIN_URL`, or at `http://127.0.0.1:9090`.

To give the values as flags, use `tollgate statusline -admin-url <url> -session <ID> -tenant <ID>`. To test the line in a terminal, run `tollgate statusline -session my-task`.

## Add a fallback

Goal: Continue a request through a second provider if the first provider fails before the response starts.

Prerequisites: Access to a second Anthropic-compatible provider, or a Google Cloud project with Claude access and Application Default Credentials.

1. Add the second provider to `providers`. For Vertex, use `kind: vertex`, `project`, and `region`; omit `api_key`.
2. Add it after the first target in each required route. Set `model` to the second provider's model ID.
3. Add prices for every fallback target to your price table, because this example has hard budgets. Set `pricing.file` to that table.
4. Run `tollgate config validate -config tollgate.yaml`.
5. Restart Tollgate.

Result: Tollgate tries the ordered targets before the first response byte. The response header `x-tollgate-provider` names the serving provider.
If no target can serve the request, read the upstream error or the 502 target list. See [reliability](../../docs/reliability.md).
