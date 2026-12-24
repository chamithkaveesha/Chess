# Chess

A real-time multiplayer chess server in Go. The server validates every move and owns both clocks. Players are matched by Elo, can reconnect mid-game, and play across horizontally scaled instances that coordinate through Redis pub/sub. A game survives the loss of the instance that owns it. Play-vs-computer runs on a pool of Stockfish workers.

> **Status:** in progress. On one server, players are matched by rating or share a link, and play rated 5+0 games. The server checks every move and runs both clocks. Running games are kept in Redis, so players can reconnect, and games continue after a server restart. Multiple instances, failover and the bot are not built yet; until then, run only one server per Redis.

## Run it

```sh
docker compose up --build
```

This starts PostgreSQL, Redis, the database migrations and the game server on <http://localhost:8080> (`/api/guest`, `/ws`, `/healthz`, `/metrics`). The web client is not in Compose yet, so start it separately (needs Node 24+):

```sh
cd web && npm install && npm run dev
```

Open <http://localhost:5173> in two different browsers (or one normal and one private window) and click **Find a 5-minute game** in both.

## Develop

Needs Go 1.27+, Node 24+ and Docker.

```sh
docker compose up -d postgres redis migrate   # dependencies only
go run ./cmd/server                           # server on :8080
cd web && npm install && npm run dev          # client on :5173, proxies /api and /ws to :8080
go test ./...                                 # all tests; needs Docker for real Postgres and Redis
go test -short ./...                          # unit tests only, no Docker
```

Settings come from environment variables; see [.env.example](.env.example).

## Layout

| Path | What it holds |
| --- | --- |
| `cmd/server` | Game server: HTTP, WebSockets, game owners, matchmaker, failover sweeper |
| `cmd/engine-worker` | Stockfish worker that takes jobs from Redis |
| `internal/game`, `clock`, `rating` | Core rules, clocks and Elo. No Redis or network code, so they can be unit tested on their own |
| `internal/store` | All Redis and PostgreSQL access |
| `internal/testenv` | PostgreSQL and Redis in Docker for the integration tests |
| `internal/…` | `auth`, `matchmaking`, `ownership`, `ws`, `engine`, `metrics`, `config` |
| `migrations/` | SQL schema (golang-migrate) |
| `web/` | React + Vite + react-chessboard client |
| `deploy/` | Docker Compose, Helm chart, Grafana dashboards |

## Stack (planned; some parts are not built yet)

Go · coder/websocket · notnil/chess · Redis (go-redis) · PostgreSQL (pgx, golang-migrate) · Prometheus · Grafana · Stockfish (UCI) · React + Vite · Docker · Kubernetes + Helm · GitHub Actions
