# Chess

A real-time multiplayer chess server in Go. The server validates every move and owns both clocks. Players are matched by Elo, can reconnect mid-game, and play across horizontally scaled instances that coordinate through Redis pub/sub. A game survives the loss of the instance that owns it. Play-vs-computer runs on a pool of Stockfish workers.

> **Status:** in progress. Players are matched by rating or share a link, and play rated 5+0 games. Three servers run behind Nginx, and players on different servers can play each other. If a server stops or dies, another one takes over its games, and nobody loses time on the clock to the outage. Prometheus and Grafana show it live. You can also play Stockfish at three levels. Kubernetes is not built yet.

## Run it

```sh
docker compose up --build
```

Open <http://localhost:8080> in two different browsers (or one normal and one private window) and click **Find a 5-minute game** in both. Alone, choose a level under **Play the computer**.

This starts Nginx with the web client, three game servers, two engine workers, PostgreSQL, Redis, Prometheus and Grafana. To see a game survive, find its owner and kill it. The game goes on after about 10 seconds:

```sh
docker compose logs server | grep "running game"   # the last line names the owner
docker kill chess-server-1                         # or -2, -3
docker compose logs server | grep "taking over"    # who took the game, and from whom
docker compose up -d                               # bring it back
```

Watch it on the dashboard at <http://localhost:3000>: the dead server's games move to the others.

## How servers share the games

- Nginx sends each new connection to any server. A player stays there until they disconnect.
- Each game is run by one server, its **owner**, which holds a 10-second lease in Redis and keeps renewing it. Only the owner can save the game: Redis rejects writes from a server that has lost the lease.
- A new game goes to the server with the fewest games. Redis checks this and hands out the lease in one step, so the games stay evenly spread even when many start at once.
- A player's server passes moves to the owner over Redis pub/sub, and repeats them until there is an answer. The owner checks the move, saves the position and publishes it to both players' servers.
- A server that shuts down hands its games over at once. If it crashes, the others take its games when the leases run out.
- One server at a time, chosen by another lease, pairs the waiting players.

### When a server crashes

1. The owner renews its lease about every 3 seconds, and each time stamps a heartbeat in the game.
2. After a crash the lease runs out. The other servers look for games without an owner every 2 seconds, and share them evenly: Redis lets exactly one server take each game.
3. The new owner charges the player to move only up to the last heartbeat, not for the outage. A crash can give a player back up to about 3 seconds, but never cost them any.
4. It sends both players the position. A move made during the outage was not lost: the player's server sends it again right away. A player who was connected to the dead server reconnects and plays the move again.

`cmd/server/crash_test.go` proves this with real processes: it kills one of three servers in the middle of 24 games, then the other two at once, and checks every move, clock and rating. In a typical run the games are back 7 to 11 seconds after the kill.

## Playing the computer

- When it is the computer's turn, the game's owner puts a job on the Redis list `engine:jobs`. An engine worker takes it, asks Stockfish for a move and sends that to the owner, which checks it like any other move.
- Workers are separate from the game servers and can be scaled on their own, so heavy thinking never slows down other games.
- If a worker dies with a job, the owner asks again after 3 seconds. Moves carry their number, so a second answer does no harm.
- The levels differ in Stockfish's skill, depth and time: see [internal/bot](internal/bot/bot.go). These games are unrated.

## Monitoring

Every server reports its own numbers on `/metrics`, and Prometheus collects them every 5 seconds. Neither is reachable through Nginx.

| Metric | What it tells |
| --- | --- |
| `chess_active_games`, `chess_connected_players` | Games and players on this server |
| `chess_move_latency_seconds` | From receiving a move until it is checked, saved and sent back |
| `chess_matchmaking_queue_size`, `chess_matchmaking_wait_seconds` | Players waiting, and how long it took to find an opponent |
| `chess_games_finished_total` | Finished games by reason |
| `chess_engine_jobs_pending` | Moves of the computer waiting for an engine worker |
| `chess_failovers_total`, `chess_failover_seconds` | Games taken over from a crashed server, and the time since its last heartbeat |

The Grafana dashboard is [deploy/grafana/chess.json](deploy/grafana/chess.json). Changes made in the browser are not kept: export the dashboard and save it to that file. Counts over a time range are estimates, and a server that crashes takes the last few seconds of its numbers with it.

## Develop

Needs Go 1.27+, Node 24+ and Docker.

```sh
docker compose up -d postgres redis migrate   # dependencies only
go run ./cmd/server                           # one server on :8080; stop the Compose stack's `web` first
go run ./cmd/engine-worker                    # to play the computer; needs Stockfish
cd web && npm install && npm run dev          # client on :5173, proxies /api and /ws to :8080
go test ./...                                 # all tests; needs Docker for real Postgres and Redis
go test -short ./...                          # unit tests only, no Docker
```

Settings come from environment variables; see [.env.example](.env.example).

## Layout

| Path | What it holds |
| --- | --- |
| `cmd/server` | Game server: HTTP, WebSockets, game owners, matchmaker, failover sweeper |
| `cmd/engine-worker`, `internal/engine` | Stockfish worker that takes jobs from Redis, and its UCI client |
| `internal/game`, `clock`, `rating` | Core rules, clocks and Elo. No Redis or network code, so they can be unit tested on their own |
| `internal/store` | All Redis and PostgreSQL access |
| `internal/testenv` | PostgreSQL and Redis in Docker for the integration tests |
| `internal/…` | `auth`, `matchmaking`, `ownership`, `ws`, `engine`, `metrics`, `config` |
| `migrations/` | SQL schema (golang-migrate) |
| `web/` | React + Vite + react-chessboard client |
| `deploy/` | Docker Compose, Helm chart, Grafana dashboards |

## Stack (planned; some parts are not built yet)

Go · coder/websocket · notnil/chess · Redis (go-redis) · PostgreSQL (pgx, golang-migrate) · Prometheus · Grafana · Stockfish (UCI) · React + Vite · Docker · Kubernetes + Helm · GitHub Actions
