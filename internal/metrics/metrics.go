// Package metrics defines the Prometheus metrics and serves /metrics.
//
// Every server reports only its own part, so the sum over all servers is the
// whole system. The dashboard is in deploy/helm/chess/files.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/chamithkaveesha/Chess/internal/game"
)

var (
	ActiveGames = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "chess_active_games",
		Help: "Games this server is running.",
	})
	ConnectedPlayers = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "chess_connected_players",
		Help: "Players connected to this server, however many tabs they have open.",
	})
	MoveLatency = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "chess_move_latency_seconds",
		Help: "Time from receiving a player's move until it is accepted, saved and sent back to them.",
		// Up to the retry limit: a move made during a failover waits for it.
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 20},
	})

	// QueueSize is 0 on all servers but the one that runs the matchmaker.
	QueueSize = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "chess_matchmaking_queue_size",
		Help: "Players waiting for an opponent, by time control.",
	}, []string{"tc"})
	MatchWait = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "chess_matchmaking_wait_seconds",
		Help:    "Time a player waited in the queue until their game started.",
		Buckets: []float64{.25, .5, 1, 2, 5, 10, 15, 20, 30, 60, 120, 300},
	})

	// EngineJobs, too, is 0 on all servers but the one that runs the matchmaker.
	EngineJobs = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "chess_engine_jobs_pending",
		Help: "Computer moves that no engine worker has started on yet.",
	})

	GamesFinished = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "chess_games_finished_total",
		Help: "Finished games, by the reason they ended.",
	}, []string{"reason"})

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

func init() {
	// Prometheus cannot see an increase in a counter that starts at 1.
	for _, reason := range []string{
		game.ReasonCheckmate, game.ReasonResign, game.ReasonTimeout, game.ReasonStalemate,
		game.ReasonInsufficientMaterial, game.ReasonThreefoldRepetition, game.ReasonFiftyMoveRule,
	} {
		GamesFinished.WithLabelValues(reason)
	}
}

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
