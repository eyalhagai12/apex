package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	BarsBackfilled = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "apex_bars_backfilled_total",
			Help: "Total number of historical bars fetched and stored via backfill, labeled by symbol.",
		},
		[]string{"symbol"},
	)

	BarsStreamed = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "apex_bars_streamed_total",
			Help: "Total number of real-time bars received and stored via the subscribe stream, labeled by symbol.",
		},
		[]string{"symbol"},
	)

	TriggersSent = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "apex_triggers_sent_total",
			Help: "Total number of strategy triggers dispatched on live bar arrival, labeled by symbol.",
		},
		[]string{"symbol"},
	)

	SignalsReceived = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "apex_signals_received_total",
			Help: "Total number of validated signals received back from strategy processes, labeled by strategy_id.",
		},
		[]string{"strategy_id"},
	)
)
