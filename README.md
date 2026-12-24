# Chess

A real-time multiplayer chess server in Go. The server validates every move and owns both clocks. Players are matched by Elo, can reconnect mid-game, and play across horizontally scaled instances that coordinate through Redis pub/sub. A game survives the loss of the instance that owns it. Play-vs-computer runs on a pool of Stockfish workers.

> **Status:** week 1 of 5. Two players can play a full 5+0 game on one server by sharing a link. The server checks every move, runs both clocks and saves finished games. Matchmaking, ratings, multiple instances and the bot are not built yet, and a running game is lost if the server restarts.

## Run it

```sh
docker compose up --build
```

This starts PostgreSQL, Redis, the database migrations and the game server on <http://localhost:8080> (`/api/guest`, `/ws`, `/healthz`, `/metrics`). The web client is not in Compose yet, so start it separately (needs Node 24+):

```sh
cd web && npm install && npm run dev
```

Open <http://localhost:5173>, create a game and open its link in a private window or another browser to play both sides.

## Develop

Needs Go 1.27+, Node 24+ and Docker.

```sh
docker compose up -d postgres redis migrate   # dependencies only
go run ./cmd/server                           # server on :8080
cd web && npm install && npm run dev          # client on :5173, proxies /api and /ws to :8080
go test -race ./...                           # tests (-race needs a C compiler; CI runs it on Linux)
```

Settings come from environment variables; see [.env.example](.env.example).

## Layout

| Path | What it holds |
| --- | --- |
| `cmd/server` | Game server: HTTP, WebSockets, game owners, matchmaker, failover sweeper |
| `cmd/engine-worker` | Stockfish worker that takes jobs from Redis |
| `internal/game`, `clock`, `rating` | Core rules, clocks and Elo. No Redis or network code, so they can be unit tested on their own |
| `internal/store` | All Redis and PostgreSQL access |
| `internal/…` | `auth`, `matchmaking`, `ownership`, `ws`, `engine`, `metrics`, `config` |
| `migrations/` | SQL schema (golang-migrate) |
| `web/` | React + Vite + react-chessboard client |
| `deploy/` | Docker Compose, Helm chart, Grafana dashboards |

## Stack (planned; some parts land in later weeks)

Go · coder/websocket · notnil/chess · Redis (go-redis) · PostgreSQL (pgx, golang-migrate) · Prometheus · Grafana · Stockfish (UCI) · React + Vite · Docker · Kubernetes + Helm · GitHub Actions
