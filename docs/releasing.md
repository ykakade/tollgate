# Releasing

This page is for maintainers. It tells you how a release is built and what to set up once before the Homebrew cask and the Docker image can be published.

## What a release builds

The release workflow `.github/workflows/release.yml` runs for each tag that starts with `v`. It has two jobs:

| Job | Tool | Output |
| --- | --- | --- |
| `release` | GoReleaser, configured in `.goreleaser.yaml` | Archives for Linux, macOS and Windows on amd64 and arm64 (zip files for Windows), `checksums.txt` with a keyless cosign signature, build provenance attestations, and the Homebrew cask `tollgate` |
| `image` | Docker Buildx, from the `Dockerfile` | The image `ghcr.io/ykakade/tollgate` for `linux/amd64` and `linux/arm64`, with an SBOM, a keyless cosign signature and a build provenance attestation |

The `image` job starts only after the `release` job succeeds.

## Make a release

1. Add the release notes in `docs/releases/vX.Y.Z.md`. The workflow stops if the file is missing.
2. Move the `Unreleased` entries of `CHANGELOG.md` to a section for the version.
3. Push a tag `vX.Y.Z` on the commit on `main`.

A tag with a prerelease suffix, for example `v0.2.0-rc.1`, makes a GitHub prerelease. GoReleaser does not push the Homebrew cask for it, and the image gets only the tag `0.2.0-rc.1`, not `latest`.

## One-time setup

### Homebrew tap

GoReleaser writes the cask to `dist/homebrew/Casks/tollgate.rb` in each release. It pushes the cask to the tap only when the secret `HOMEBREW_TAP_GITHUB_TOKEN` is set. Without the secret, the release still succeeds.

1. Make a public repository `ykakade/homebrew-tap` with a `main` branch, for example with a README. Homebrew finds the tap `ykakade/tap` from this name. GoReleaser makes the `Casks` folder.
2. Make a fine-grained personal access token with access to `ykakade/homebrew-tap` only, and the repository permission **Contents: Read and write**. The `GITHUB_TOKEN` of the workflow cannot write to another repository.
3. In `ykakade/tollgate`, add the token as the Actions secret `HOMEBREW_TAP_GITHUB_TOKEN`.
4. After the next release, check the cask:

   ```sh
   brew install ykakade/tap/tollgate
   tollgate version
   ```

A release that ran without the secret has no cask in the tap. The next release with the secret pushes a cask for its own version.

The macOS binaries are not signed or notarized. The cask removes the quarantine attribute after the install, so Gatekeeper does not block the binary. To sign and notarize instead, add an Apple Developer ID certificate and the `notarize` section of GoReleaser, and then remove the `hooks` of the cask.

### Container registry

The `image` job pushes to the GitHub Container Registry with the `GITHUB_TOKEN` of the workflow. It needs no secret.

1. After the first release with the image, open the package `tollgate` in the packages of `ykakade` on GitHub.
2. In the package settings, set the visibility to **Public**. A new package is private, so `docker pull` fails for other users.
3. Make sure that the package is connected to the repository `ykakade/tollgate`. The image label `org.opencontainers.image.source` normally connects it.

## Check a release locally

These checks do not publish anything:

```sh
goreleaser check
goreleaser release --snapshot --clean --skip=sign
make image
make image-check
```

The snapshot writes the archives and the cask to `dist/`. Use the GoReleaser version in the release workflow.

The `Release snapshot` job of the CI workflow runs `goreleaser check` and the snapshot build for each pull request and each push to `main`. It signs nothing, publishes nothing, and needs no secret, so a broken GoReleaser configuration fails in CI before you push a tag.
