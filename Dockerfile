# syntax=docker/dockerfile:1
# The AWS gateway's image: the AWS pack runs it in a kind cluster or a docker
# session, and `docker run -p 4566:4566` runs it bare.
#
# Distroless, static, non-root. Base images are pinned by digest; Renovate
# moves the pins.

# The web console, embedded into the binary by the build stage. Platform-
# independent output, so it builds once on the build host.
FROM --platform=$BUILDPLATFORM node:24.15.0-alpine@sha256:d1b3b4da11eefd5941e7f0b9cf17783fc99d9c6fc34884a665f40a06dbdfc94f AS ui
WORKDIR /src
COPY web/package.json web/package-lock.json web/
RUN --mount=type=cache,target=/root/.npm cd web && npm ci --no-audit --no-fund
COPY web/ web/
RUN cd web && npm run build && test -f /src/internal/console/dist/index.html

# Cross-compiles on the build host rather than emulating the target.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY . .
COPY --from=ui /src/internal/console/dist/ internal/console/dist/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    test -f internal/console/dist/index.html && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOWORK=off \
    go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/gateway ./cmd/gateway

# The distroless `nonroot` variant runs as uid 65532 and carries CA
# certificates, /etc/passwd and tzdata.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
LABEL org.opencontainers.image.title="localcloud-aws" \
      org.opencontainers.image.description="AWS APIs on one port, in memory, for tests and local development" \
      org.opencontainers.image.source="https://github.com/localcloud-io/localcloud-aws" \
      org.opencontainers.image.licenses="Apache-2.0"
EXPOSE 4566
# The pack's pod and container replace CMD with their own flags.
ENTRYPOINT ["/usr/local/bin/gateway"]
CMD ["-listen", ":4566"]

# The published image: GoReleaser's build context holds <os>/<arch>/<binary>
# for the platform being built, so this stage compiles nothing; it ships the
# same binary as the release archives. See dockers_v2 in .goreleaser.yaml.
FROM runtime AS release
ARG TARGETOS TARGETARCH
COPY ${TARGETOS}/${TARGETARCH}/gateway /usr/local/bin/gateway

# The eks image (ghcr.io/localcloud-io/localcloud-aws-eks): the eks module's
# cmd/eks, one binary for every process kind-aws runs in a cluster (the Pod
# Identity webhook and agent, the ALB stand-in's router, the trust bundle
# init container) or beside it (the load balancer controller and its
# proxies). Manifests give it only arguments, so the entrypoint's path is
# free. Non-root by default; the agent and the load balancer controller ask
# for root where they run. `make image-eks` builds --target eks.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS eks-build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY eks/ .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/eks ./cmd/eks

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS eks-runtime
LABEL org.opencontainers.image.title="localcloud-aws-eks" \
      org.opencontainers.image.description="The in-cluster parts of a kind cluster shaped like EKS (kind-aws)" \
      org.opencontainers.image.source="https://github.com/localcloud-io/localcloud-aws" \
      org.opencontainers.image.licenses="Apache-2.0"
ENTRYPOINT ["/usr/local/bin/eks"]

# The published eks image, from GoReleaser's build context as `release` is.
FROM eks-runtime AS eks-release
ARG TARGETOS TARGETARCH
COPY ${TARGETOS}/${TARGETARCH}/eks /usr/local/bin/eks

FROM eks-runtime AS eks
COPY --from=eks-build /out/eks /usr/local/bin/eks

# Default: built from source (`make image`, CI). Last, so a bare
# `docker build .` gets it.
FROM runtime
COPY --from=build /out/gateway /usr/local/bin/gateway
