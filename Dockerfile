# syntax=docker/dockerfile:1
# The Tollgate release image. The release workflow builds it for linux/amd64
# and linux/arm64 and pushes it to ghcr.io/ykakade/tollgate. To build it
# locally, run "docker build -t tollgate:local .".
#
# The build stage runs on the build machine and cross-compiles, so a
# multi-platform build needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG TARGETOS
ARG TARGETARCH
# The build context has no .git folder, so the toolchain cannot record the
# version and the commit. The release workflow gives them here.
ARG VERSION=""
ARG COMMIT=""
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X github.com/ykakade/tollgate/internal/buildinfo.linkVersion=${VERSION} -X github.com/ykakade/tollgate/internal/buildinfo.linkCommit=${COMMIT}" \
      -o /out/tollgate ./cmd/tollgate \
 && mkdir -p /out/state/data /out/etc \
 && ln -s /var/lib/tollgate/data /out/etc/data

# Distroless: no shell and no package manager. The nonroot tag runs as
# UID 65532.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/tollgate /usr/local/bin/tollgate
# The folder /var/lib/tollgate/data belongs to the user of the image. Mount
# a volume there to keep the usage file. Tollgate resolves a relative usage
# path, such as ./data/usage.jsonl of "tollgate init", from the folder of
# the configuration file, so /etc/tollgate/data is a link to that folder.
COPY --from=build --chown=65532:65532 /out/state/ /var/lib/tollgate/
COPY --from=build /out/etc/ /etc/tollgate/
WORKDIR /var/lib/tollgate
USER 65532:65532
# 8080 is the gateway. The admin port, 9090, listens on 127.0.0.1 by
# default, so publish it only if server.admin_listen is ":9090".
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --start-interval=2s --retries=3 \
  CMD ["tollgate", "healthcheck"]
ENTRYPOINT ["tollgate"]
CMD ["serve", "-config", "/etc/tollgate/tollgate.yaml"]
