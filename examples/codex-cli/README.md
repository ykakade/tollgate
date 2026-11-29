# Codex CLI example

This example sends the requests of Codex CLI through Tollgate. Codex CLI uses the OpenAI Responses API, and Tollgate meters its spend against the month and session budgets.

Prerequisites:

- Tollgate. See [Build from source](../../docs/quickstart.md#build-from-source).
- Codex CLI.
- An OpenAI API key.

1. Copy `tollgate.yaml` from this directory to your working directory.
2. Make a key for Codex CLI:

   ```sh
   tollgate keys create -id codex
   ```

3. Add the two lines that the command shows to the `keys` list in `tollgate.yaml`.
4. Set your OpenAI API key, and start Tollgate:

   ```sh
   export OPENAI_API_KEY=<your OpenAI API key>
   tollgate serve -config tollgate.yaml
   ```

5. Add the lines of [`config.toml`](config.toml) to `~/.codex/config.toml`. If the file already has a `model` or a `model_provider` line, replace that line.
6. In a different terminal, set the Tollgate key and start Codex CLI:

   ```sh
   export TOLLGATE_API_KEY=<your Tollgate key>
   codex
   ```

Result: Codex CLI works as usual. Tollgate writes one log line for each request, with the tokens and the cost of the request. The file `data/usage.jsonl` gets one line for each request. Each Codex CLI conversation gets its own session ID that starts with `auto-`, so the session budget applies to each conversation. `codex resume` continues the session of the conversation.

To give all requests from one shell the same session ID, remove the `#` from the `env_http_headers` line in `config.toml`. Then set the ID before you start Codex CLI:

```sh
export TOLLGATE_SESSION=my-task
```

If the month budget or the session budget has no money left, Codex CLI shows `unexpected status 402 Payment Required` with the Tollgate message. Codex CLI first tries the request again, up to the `stream_max_retries` value of the provider (default 5). Tollgate refuses each of these requests before the provider gets them, so they cost nothing. To continue, increase `limit_usd`, or start a new conversation. Then restart Tollgate if you changed the file.

If the provider fails during a response, Tollgate ends the stream with a `response.failed` event. Codex CLI shows the Tollgate message, for example `The connection to the provider "openai" failed during the response`, and tries again.

If Codex CLI shows `The key cannot use the model`, read the model name in the message. Add a route for that model, and add the model to the `models` list of the tenant. If the tenant has a budget, the model also needs a price. Then restart Tollgate.

If Codex CLI shows `The API key is not valid`, make sure that `TOLLGATE_API_KEY` is the key that starts with `tg_`, not your OpenAI API key.

## Limits

- Tollgate proxies only `POST /v1/responses`. It does not proxy the other Responses endpoints, such as the remote compaction endpoint or WebSocket mode. In tests with Codex CLI 0.172.0 and this configuration, Codex CLI sent only `POST /v1/responses`.
- Each target of a route must support `/v1/responses`. OpenAI does. For other OpenAI-format servers, read the server documentation.
- Tollgate does not translate requests. A fallback target must be an `openai` provider. See [ADR 0034](../../docs/adr/0034-responses-api.md).

## Add a fallback

Goal: Continue a request through a second OpenAI account or region if the first provider fails before the response starts.

Prerequisites: A second provider with the OpenAI Responses API, for example a second OpenAI project key.

1. Add the second provider to `providers`, with `kind: openai`, its `base_url` if it is not OpenAI, and its `api_key`.
2. Add it after the first target in each route.
3. If the second provider has other prices, add entries for its provider name to your price table. Set `pricing.file` to that table.
4. Run `tollgate config validate -config tollgate.yaml`.
5. Restart Tollgate.

Result: Tollgate tries the ordered targets before the first response byte. The response header `x-tollgate-provider` names the serving provider.
If no target can serve the request, read the upstream error or the 502 target list. See [reliability](../../docs/reliability.md).
