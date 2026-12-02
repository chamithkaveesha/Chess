# syntax=docker/dockerfile:1

# One build stage compiles both binaries; each runtime stage is its own image:
#   docker build --target server        -t chess-server .
#   docker build --target engine-worker -t chess-engine-worker .
# The build stage runs on the host's platform and cross-compiles, so
# multi-arch builds (amd64 + arm64) with docker buildx stay fast.

ARG GO_VERSION=1.27.4

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# Engine worker: needs a Stockfish binary next to it.
FROM debian:trixie-slim AS engine-worker
RUN apt-get update \
    && apt-get install -y --no-install-recommends stockfish \
    && rm -rf /var/lib/apt/lists/*
ENV PATH="/usr/games:${PATH}"
COPY --from=build /out/engine-worker /usr/local/bin/engine-worker
USER nobody
ENTRYPOINT ["/usr/local/bin/engine-worker"]

# Game server: a static binary on distroless, running as non-root.
# Last stage, so a plain `docker build .` produces the server.
FROM gcr.io/distroless/static-debian13:nonroot AS server
COPY --from=build /out/server /usr/local/bin/server
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
