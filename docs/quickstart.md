# Quick start

This page tells you how to install Tollgate, send a first request through it, and connect Claude Code or Codex CLI.

## Install with Homebrew

On macOS, add the Tollgate repository as a Homebrew tap, and then install the cask:

```sh
brew tap ykakade/tollgate https://github.com/ykakade/tollgate
brew install ykakade/tollgate/tollgate
tollgate version
```

The `brew tap` command needs the full repository URL because the repository name does not start with `homebrew-`.

The cask installs `tollgate` only. To get the `fakeprovider` test server too, use a release archive. The macOS binaries are not notarized, so the cask removes the macOS quarantine attribute after it installs the binary.

The cask is available from v0.2.0. Homebrew compares the SHA-256 of the downloaded archive with the value in the cask. To verify the build provenance of the archive too, use the GitHub CLI on the file in the Homebrew cache:

```sh
gh attestation verify "$(brew --cache --cask ykakade/tollgate/tollgate)" --repo ykakade/tollgate
```

## Install a release binary

Release binaries are available for Linux, macOS, and Windows on amd64 and arm64. Each archive has `tollgate` and the `fakeprovider` test server. For Windows, see [Install on Windows](#install-on-windows).

Prerequisites: `curl` and `tar`, and `sha256sum` on Linux or `shasum` on macOS.

1. Download and extract the archive for your system and CPU:

   ```sh
   VERSION=0.2.0
   OS=linux   # or darwin for macOS
   ARCH=amd64 # or arm64
   ARCHIVE="tollgate_${VERSION}_${OS}_${ARCH}.tar.gz"
   curl -fsSLO "https://github.com/ykakade/tollgate/releases/download/v${VERSION}/${ARCHIVE}"
   curl -fsSLO "https://github.com/ykakade/tollgate/releases/download/v${VERSION}/checksums.txt"
   grep " ${ARCHIVE}\$" checksums.txt | sha256sum -c   # on macOS: shasum -a 256 -c
   tar -xzf "${ARCHIVE}" tollgate fakeprovider
   ```

   macOS archives are available from v0.2.0.

2. Optional: verify the build provenance with the GitHub CLI:

   ```sh
   gh attestation verify "${ARCHIVE}" --repo ykakade/tollgate
   ```

3. Optional: verify the signature of the checksum file with [cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

   ```sh
   curl -fsSLO "https://github.com/ykakade/tollgate/releases/download/v${VERSION}/checksums.txt.sigstore.json"
   cosign verify-blob checksums.txt \
     --bundle checksums.txt.sigstore.json \
     --certificate-identity "https://github.com/ykakade/tollgate/.github/workflows/release.yml@refs/tags/v${VERSION}" \
     --certificate-oidc-issuer https://token.actions.githubusercontent.com
   ```

4. Show the version:

   ```sh
   ./tollgate version
   ```

Result: Tollgate shows its version, its commit, and the Go version.

If the checksum check reports a mismatch, download the archive again. Do not use an archive that fails the check.

The binaries are not notarized. If you download an archive with a browser on macOS, macOS can refuse to start the binary. Then run `xattr -d com.apple.quarantine tollgate fakeprovider`. `curl` does not set this attribute.

The procedures below use `./bin/tollgate`. With a release archive, use `./tollgate` and `./fakeprovider`.

### Install on Windows

Windows archives are zip files, available from v0.2.0. In PowerShell:

1. Download the archive, check it against the checksum file, and extract it:

   ```powershell
   $Version = "0.2.0" # the version that you install
   $Arch = "amd64"    # or arm64
   $Archive = "tollgate_${Version}_windows_${Arch}.zip"
   $Base = "https://github.com/ykakade/tollgate/releases/download/v$Version"
   Invoke-WebRequest "$Base/$Archive" -OutFile $Archive
   Invoke-WebRequest "$Base/checksums.txt" -OutFile checksums.txt
   $Expected = ((Get-Content checksums.txt) -like "* $Archive").Split(" ")[0]
   if ((Get-FileHash $Archive -Algorithm SHA256).Hash -ne $Expected) { throw "checksum mismatch" }
   Expand-Archive $Archive -DestinationPath tollgate
   ```

2. Optional: verify the build provenance and the signature of the checksum file:

   ```powershell
   gh attestation verify $Archive --repo ykakade/tollgate
   Invoke-WebRequest "$Base/checksums.txt.sigstore.json" -OutFile checksums.txt.sigstore.json
   cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json `
     --certificate-identity "https://github.com/ykakade/tollgate/.github/workflows/release.yml@refs/tags/v$Version" `
     --certificate-oidc-issuer https://token.actions.githubusercontent.com
   ```

3. Show the version:

   ```powershell
   .\tollgate\tollgate.exe version
   ```

Result: Tollgate shows its version, its commit, and the Go version. With the archive, use `.\tollgate\tollgate.exe` and `.\tollgate\fakeprovider.exe` in the procedures below.

The Windows binaries are not signed with Authenticode, so Microsoft Defender SmartScreen can show a warning when you start them from Explorer. The checksum and the cosign signature show that the files come from the release workflow.

## Run with Docker

The image `ghcr.io/ykakade/tollgate` is available for Linux on amd64 and arm64, from v0.2.0. It has only the `tollgate` binary on a distroless base, and it runs as the user 65532, not as root. Each version has the tags `X.Y.Z` and `X.Y`. The newest release that is not a prerelease also has the tag `latest`.

The image reads its configuration from `/etc/tollgate/tollgate.yaml` and writes the usage file to `/var/lib/tollgate/data`. Its `HEALTHCHECK` runs `tollgate healthcheck`, which sends a request to `http://127.0.0.1:8080/healthz`.

1. Make a configuration file, and add a key to it as in [Send a first request](#send-a-first-request):

   ```sh
   docker run --rm ghcr.io/ykakade/tollgate:latest init > tollgate.yaml
   docker run --rm ghcr.io/ykakade/tollgate:latest keys create -id laptop
   ```

2. Start the gateway. The volume `tollgate-data` keeps the usage file, and with it the month spend, when the container restarts:

   ```sh
   docker run --detach --name tollgate \
     --publish 127.0.0.1:8080:8080 \
     --env ANTHROPIC_API_KEY \
     --volume "$PWD/tollgate.yaml:/etc/tollgate/tollgate.yaml:ro" \
     --volume tollgate-data:/var/lib/tollgate/data \
     ghcr.io/ykakade/tollgate:latest
   ```

3. Check the health of the container:

   ```sh
   docker inspect --format '{{.State.Health.Status}}' tollgate
   curl http://127.0.0.1:8080/healthz
   ```

Result: Docker shows `healthy` after a few seconds, and `/healthz` answers `{"status":"ok"}`.

If the configuration file has another `server.listen` port, change the health check too, for example with `--health-cmd "tollgate healthcheck -url http://127.0.0.1:8081/healthz"`.

The admin port listens on `127.0.0.1:9090` in the container by default, so it is not available from the host. To open the dashboard, set `server.admin_listen: ":9090"` and `server.admin_token: env:TOLLGATE_ADMIN_TOKEN`, then add `--publish 127.0.0.1:9090:9090 --env TOLLGATE_ADMIN_TOKEN` to `docker run`.

To verify the image signature and its build provenance:

```sh
VERSION=0.2.0 # the version that you run
cosign verify "ghcr.io/ykakade/tollgate:${VERSION}" \
  --certificate-identity "https://github.com/ykakade/tollgate/.github/workflows/release.yml@refs/tags/v${VERSION}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify "oci://ghcr.io/ykakade/tollgate:${VERSION}" --repo ykakade/tollgate
```

To build the image from source, run `make image`. `make image-check` starts it and checks the health check.

## Install with Go

On a system that has no release binary, install with Go:

```sh
go install github.com/ykakade/tollgate/cmd/tollgate@latest
```

## Build from source

Prerequisites:

- Go (the version in `go.mod`)
- GNU Make

1. Clone the repository:

   ```sh
   git clone https://github.com/ykakade/tollgate.git
   cd tollgate
   ```

2. Build the binaries:

   ```sh
   make build
   ```

3. Show the version:

   ```sh
   ./bin/tollgate version
   ```

Result: Tollgate shows its version, its commit, and the Go version.

If the build fails, make sure that your Go version is the same as or later than the version in `go.mod`.

## Send a first request

Goal: send a request through Tollgate without a provider key.

Prerequisites: the binaries from one of the procedures above.

1. Start the fake provider:

   ```sh
   ./bin/fakeprovider -listen 127.0.0.1:8090
   ```

2. In a different terminal, make a configuration file:

   ```sh
   ./bin/tollgate init > tollgate.yaml
   ```

3. In `tollgate.yaml`, set the `base_url` of the `anthropic` provider to `http://127.0.0.1:8090`.
4. Make a key:

   ```sh
   ./bin/tollgate keys create -id laptop
   ```

5. Add the two lines that the command shows to the `keys` list of the tenant `personal` in `tollgate.yaml`. Remove `[]` after `keys:`.
6. Start Tollgate. The fake provider accepts any provider key:

   ```sh
   ANTHROPIC_API_KEY=fake ./bin/tollgate serve -config tollgate.yaml
   ```

7. In a third terminal, send a streaming request with your Tollgate key:

   ```sh
   curl http://127.0.0.1:8080/v1/messages \
     -H "x-api-key: <your Tollgate key>" \
     -H "anthropic-version: 2023-06-01" \
     -H "content-type: application/json" \
     -d '{"model":"claude-sonnet-5-5","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Say hello."}]}'
   ```

8. Open the dashboard at `http://127.0.0.1:9090`.

Result: Tollgate sends the event stream of the fake provider, with the text `Hello from the Tollgate fake provider.` Tollgate writes a log line with the tokens and the cost of the request. The dashboard shows the request.

If Tollgate does not start, run `./bin/tollgate config validate -config tollgate.yaml`. It shows each error with its line number.

## Connect Claude Code

The [Claude Code example](../examples/claude-code/README.md) has the steps: copy its `tollgate.yaml`, make a key, start Tollgate with your Anthropic API key, and start Claude Code with `ANTHROPIC_BASE_URL=http://127.0.0.1:8080` and the Tollgate key in `ANTHROPIC_AUTH_TOKEN`. Or set `TOLLGATE_KEY` and run `tollgate claude`, which also adds a session ID and a status line with the money left in the budgets. The example also has session budgets, fallbacks and the common errors.

## Connect Codex CLI

The [Codex CLI example](../examples/codex-cli/README.md) has the steps: copy its `tollgate.yaml`, make a key, start Tollgate with your OpenAI API key, add the lines of its `config.toml` to `~/.codex/config.toml`, and start Codex CLI with the Tollgate key in `TOLLGATE_API_KEY`. Each request to `/v1/responses` writes one log line and one usage event with its cost. The example also has sessions, fallbacks and the common errors.

## Try the demo stack

If you have Docker Compose, run `make demo`. It starts Tollgate, fake providers, a load generator, Prometheus, Grafana and Jaeger.
Open Grafana at `http://127.0.0.1:3000`. Run `make demo-down` to stop the stack. See [the demo stack](observability.md#demo-stack).

To see the dashboard with synthetic data and no Docker, run `tollgate demo`. It starts fake providers in the same process, writes 7 days of synthetic usage, and sends live requests. Use `-listen` and `-admin-listen` to change the ports, and `-dir` to keep the demo files after the demo stops.

## Commands

| Command | What it does |
| --- | --- |
| `tollgate serve` | Starts the gateway. |
| `tollgate demo` | Starts a demo with fake providers, synthetic usage, and the dashboard. Needs no API key. |
| `tollgate claude` | Starts Claude Code through Tollgate, with a session ID and a budget status line. |
| `tollgate statusline` | Shows the money left in the budgets, for the Claude Code status line. |
| `tollgate init` | Shows a starter configuration file. |
| `tollgate keys create -id <name>` | Makes a key and shows its hash for the configuration file. |
| `tollgate config validate` | Checks the configuration file and shows all errors. |
| `tollgate report` | Shows cost and token totals from the usage file. |
| `tollgate healthcheck` | Sends a request to `/healthz` of a running gateway, and exits with 1 if it does not answer with status 200. The Docker image uses it. |
| `tollgate version` | Shows the version. |

## Next steps

- [Configuration](configuration.md): each field of the configuration file.
- [Rate limits and budgets](limits.md): how Tollgate counts, and the tolerances.
- [Reliability](reliability.md): retries, fallbacks and circuit breakers.
