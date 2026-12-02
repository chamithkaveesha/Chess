// Package metrics defines the Prometheus metrics and serves /metrics.
//
// Planned metrics (see the build plan, "Monitoring"):
// chess_active_games, chess_connected_players, chess_move_latency_seconds,
// chess_matchmaking_queue_size, chess_failovers_total,
// chess_games_finished_total{reason} and chess_engine_jobs_pending.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Handler serves the default registry, which already includes Go runtime
// and process metrics.
func Handler() http.Handler {
	return promhttp.Handler()
}
