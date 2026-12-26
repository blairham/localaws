# syntax=docker/dockerfile:1
# localaws's image: `localaws start` runs it in a kind cluster, and
# `docker run -p 4566:4566` runs it bare.
#
# Distroless, static, non-root. Base images are pinned by digest; Renovate
# moves the pins.

# Cross-compiles on the build host rather than emulating the target.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/localaws ./cmd/localaws

# The distroless `nonroot` variant runs as uid 65532 and carries CA
# certificates, /etc/passwd and tzdata.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
LABEL org.opencontainers.image.title="localaws" \
      org.opencontainers.image.description="AWS APIs on one port, in memory, for tests and local development" \
      org.opencontainers.image.source="https://github.com/blairham/localaws" \
      org.opencontainers.image.licenses="Apache-2.0"
EXPOSE 4566
# The kind runtime's pod replaces CMD with its own serve flags.
ENTRYPOINT ["/usr/local/bin/localaws"]
CMD ["serve", "-listen", ":4566"]

# The published image: GoReleaser's build context holds <os>/<arch>/<binary>
# for the platform being built, so this stage compiles nothing; it ships the
# same binary as the release archives. See dockers_v2 in .goreleaser.yaml.
FROM runtime AS release
ARG TARGETOS TARGETARCH
COPY ${TARGETOS}/${TARGETARCH}/localaws /usr/local/bin/localaws

# Default: built from source (`make image`, CI). Last, so a bare
# `docker build .` gets it.
FROM runtime
COPY --from=build /out/localaws /usr/local/bin/localaws
