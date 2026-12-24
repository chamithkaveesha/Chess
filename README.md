# Chess

A real-time multiplayer chess server in Go. The server validates every move and owns both clocks. Players are matched by Elo, can reconnect mid-game, and play across horizontally scaled instances that coordinate through Redis pub/sub. A game survives the loss of the instance that owns it. Play-vs-computer runs on a pool of Stockfish workers.

> **Status:** in progress. Players are matched by rating or share a link, and play rated 5+0 games. Three servers run behind Nginx, and players on different servers can play each other. If a server stops or dies, another one takes over its games. Monitoring, Kubernetes and the bot are not built yet.

## Run it

```sh
docker compose up --build
```

Open <http://localhost:8080> in two different browsers (or one normal and one private window) and click **Find a 5-minute game** in both.

This starts Nginx with the web client, three game servers, PostgreSQL and Redis. To see a game survive, find its owner and kill it:

```sh
docker compose logs server | grep "running game"   # the last line names the owner
docker kill chess-server-1                         # or -2, -3
docker compose up -d                               # bring it back
```

## How servers share the games

- Nginx sends each new connection to any server. A player stays there until they disconnect.
- Each game is run by one server, its **owner**, which holds a 10-second lease in Redis and keeps renewing it. Only the owner can save the game: Redis rejects writes from a server that has lost the lease.
- A player's server passes moves to the owner over Redis pub/sub, and repeats them until there is an answer. The owner checks the move, saves the position and publishes it to both players' servers.
- A server that shuts down hands its games over at once. If it crashes, the others take its games when the leases run out.
- One server at a time, chosen by another lease, pairs the waiting players.

## Develop

Needs Go 1.27+, Node 24+ and Docker.

```sh
docker compose up -d postgres redis migrate   # dependencies only
go run ./cmd/server                           # one server on :8080; stop the Compose stack's `web` first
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
