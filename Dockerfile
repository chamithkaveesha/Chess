# syntax=docker/dockerfile:1

# One build stage compiles both binaries, another the web client; each runtime
# stage is its own image:
#   docker build --target server        -t chess-server .
#   docker build --target engine-worker -t chess-engine-worker .
#   docker build --target web           -t chess-web .
#   docker build --target migrate       -t chess-migrate .
# The build stage runs on the host's platform and cross-compiles, so
# multi-arch builds (amd64 + arm64) with docker buildx stay fast.

ARG GO_VERSION=1.27.4

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

FROM --platform=$BUILDPLATFORM node:24-alpine AS web-build
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web .
RUN npm run build

# Web: Nginx with the built client, in front of the game servers.
FROM nginx:1.30-alpine AS web
COPY deploy/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=web-build /web/dist /usr/share/nginx/html

# Migrations: the tool together with our SQL files.
FROM migrate/migrate:v4.20.1 AS migrate
COPY migrations /migrations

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
