// Package metrics defines the Prometheus metrics and serves /metrics.
//
// Planned metrics (see the build plan, "Monitoring"):
// chess_active_games, chess_connected_players, chess_move_latency_seconds,
// chess_matchmaking_queue_size, chess_games_finished_total{reason} and
// chess_engine_jobs_pending.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	failovers = promauto.NewCounter(prometheus.CounterOpts{
		Name: "chess_failovers_total",
		Help: "Games this server took over from one that crashed.",
	})
	failoverSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "chess_failover_seconds",
		Help:    "Time from the last heartbeat of a crashed server until this server took over its game.",
		Buckets: []float64{2, 4, 6, 8, 10, 11, 12, 13, 14, 16, 20, 30, 60},
	})
)

// Failover records a game taken over from a crashed server that had been silent
// for the given time.
func Failover(silent time.Duration) {
	failovers.Inc()
	failoverSeconds.Observe(silent.Seconds())
}

// Handler serves the default registry, which already includes Go runtime
// and process metrics.
func Handler() http.Handler {
	return promhttp.Handler()
}
