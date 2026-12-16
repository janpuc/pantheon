package telemetry

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type SubRunnerMetrics struct {
	turnsTotal   *prometheus.CounterVec
	turnDuration *prometheus.HistogramVec
	tokensTotal  *prometheus.CounterVec
	Inflight     prometheus.Gauge
}

func NewSubRunnerMetrics(reg prometheus.Registerer) *SubRunnerMetrics {
	m := &SubRunnerMetrics{
		turnsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_sub_runner_turns_total",
			Help: "Total subscription runner turns completed by role, model, adapter, and status.",
		}, []string{"role", "model", "adapter", "status"}),
		turnDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_sub_runner_turn_duration_seconds",
			Help:    "Duration of subscription runner turns in seconds.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 40, 80, 160, 320},
		}, []string{"role", "model", "adapter"}),
		tokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_sub_runner_tokens_total",
			Help: "Total tokens consumed by model and kind (input, cached, output).",
		}, []string{"model", "kind"}),
		Inflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_sub_runner_inflight",
			Help: "Number of currently in-flight /v1/turn requests.",
		}),
	}
	if reg != nil {
		reg.MustRegister(m.turnsTotal, m.turnDuration, m.tokensTotal, m.Inflight)
	}
	return m
}

func (m *SubRunnerMetrics) ObserveTurn(role, model, adapter, status string, dur time.Duration, inTok, cachedTok, outTok int) {
	if m == nil {
		return
	}
	m.turnsTotal.WithLabelValues(role, model, adapter, status).Inc()
	m.turnDuration.WithLabelValues(role, model, adapter).Observe(dur.Seconds())
	if inTok > 0 {
		m.tokensTotal.WithLabelValues(model, "input").Add(float64(inTok))
	}
	if cachedTok > 0 {
		m.tokensTotal.WithLabelValues(model, "cached").Add(float64(cachedTok))
	}
	if outTok > 0 {
		m.tokensTotal.WithLabelValues(model, "output").Add(float64(outTok))
	}
}
