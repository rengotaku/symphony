// Package observability provides the Prometheus-backed implementation of
// pool.MetricsRecorder and the HTTP scrape endpoint mounted by the daemon.
//
// All metrics carry a `phase` label per #223 — qa and review have different
// mention rates, lifetimes, and mode mixes, so the rolled-up series would be
// misleading. `repo` is included where it is naturally low-cardinality (one
// label per active GitHub repo); `mention_id` and `issue_number` are
// explicitly excluded so we cannot accidentally explode the cardinality.
package observability

import (
	"github.com/prometheus/client_golang/prometheus"

	"symphony/internal/runner/pool"
)

// PrometheusRecorder is the production pool.MetricsRecorder. Construct with
// NewPrometheusRecorder; register with prometheus.MustRegister or pass a
// prometheus.Registerer via NewPrometheusRecorderWith.
type PrometheusRecorder struct {
	hit            *prometheus.CounterVec   // {repo, phase}
	miss           *prometheus.CounterVec   // {repo, phase, reason}
	warmed         *prometheus.CounterVec   // {repo, phase}
	destroyed      *prometheus.CounterVec   // {repo, phase, reason}
	restart        *prometheus.CounterVec   // {repo, phase, reason}
	breaker        *prometheus.CounterVec   // {repo, phase}
	mentionLatency *prometheus.HistogramVec // {repo, phase, mode}
	turnDuration   *prometheus.HistogramVec // {repo, phase, mode}
	active         *prometheus.GaugeVec     // {phase}
	tokens         *prometheus.CounterVec   // {repo, phase, kind}
}

// NewPrometheusRecorder constructs a recorder and registers all collectors
// with the default Prometheus registry. Most callers should use this.
func NewPrometheusRecorder() *PrometheusRecorder {
	return NewPrometheusRecorderWith(prometheus.DefaultRegisterer)
}

// NewPrometheusRecorderWith constructs a recorder against the supplied
// registerer. Tests use this with a fresh prometheus.NewRegistry() to keep
// collector state isolated across cases.
func NewPrometheusRecorderWith(reg prometheus.Registerer) *PrometheusRecorder {
	r := &PrometheusRecorder{
		hit: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_hit_total",
			Help: "Number of mention dispatches served by the long-running pool worker.",
		}, []string{"repo", "phase"}),

		miss: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_miss_total",
			Help: "Number of mention dispatches that fell back off the pool path. reason=cold_start|fallback|circuit_breaker.",
		}, []string{"repo", "phase", "reason"}),

		warmed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_warmed_total",
			Help: "Number of pool processes successfully spawned.",
		}, []string{"repo", "phase"}),

		destroyed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_destroyed_total",
			Help: "Number of pool processes destroyed, labelled by cause.",
		}, []string{"repo", "phase", "reason"}),

		restart: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_restart_total",
			Help: "Number of pool restarts (destroy + planned replacement). reason=token_threshold|mode_switch|health_check_failure|status_transition.",
		}, []string{"repo", "phase", "reason"}),

		breaker: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_circuit_breaker_total",
			Help: "Number of circuit-breaker OPEN transitions per pool key.",
		}, []string{"repo", "phase"}),

		mentionLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "symphony_pool_mention_latency_seconds",
			Help:    "Wall-clock seconds from dispatcher entry to first assistant text.",
			Buckets: prometheus.ExponentialBuckets(0.1, 2, 12), // 0.1s .. ~400s
		}, []string{"repo", "phase", "mode"}),

		turnDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "symphony_pool_turn_duration_seconds",
			Help:    "Wall-clock seconds the pool or fallback spent producing a turn response.",
			Buckets: prometheus.ExponentialBuckets(0.1, 2, 12),
		}, []string{"repo", "phase", "mode"}),

		active: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "symphony_pool_active",
			Help: "Current number of live pool processes, by phase.",
		}, []string{"phase"}),

		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_pool_token_usage_total",
			Help: "Tokens consumed by the pool path. kind=input|output|cache_creation|cache_read.",
		}, []string{"repo", "phase", "kind"}),
	}

	reg.MustRegister(
		r.hit, r.miss, r.warmed, r.destroyed, r.restart, r.breaker,
		r.mentionLatency, r.turnDuration, r.active, r.tokens,
	)
	return r
}

// repoLabel concatenates owner/repo into a single label value. The pair is
// inherently low-cardinality (one entry per active GitHub repo) and putting
// them in one label keeps the queries simple.
func repoLabel(k pool.Key) string {
	return k.Owner + "/" + k.Repo
}

func (r *PrometheusRecorder) OnPoolHit(k pool.Key) {
	r.hit.WithLabelValues(repoLabel(k), k.Phase.String()).Inc()
}

func (r *PrometheusRecorder) OnPoolMiss(k pool.Key, reason string) {
	r.miss.WithLabelValues(repoLabel(k), k.Phase.String(), reason).Inc()
}

func (r *PrometheusRecorder) OnPoolWarmed(k pool.Key) {
	r.warmed.WithLabelValues(repoLabel(k), k.Phase.String()).Inc()
	r.active.WithLabelValues(k.Phase.String()).Inc()
}

func (r *PrometheusRecorder) OnPoolDestroyed(k pool.Key, reason string) {
	r.destroyed.WithLabelValues(repoLabel(k), k.Phase.String(), reason).Inc()
	r.active.WithLabelValues(k.Phase.String()).Dec()
}

func (r *PrometheusRecorder) OnPoolRestart(k pool.Key, reason string) {
	r.restart.WithLabelValues(repoLabel(k), k.Phase.String(), reason).Inc()
}

func (r *PrometheusRecorder) OnCircuitBreakerOpened(k pool.Key) {
	r.breaker.WithLabelValues(repoLabel(k), k.Phase.String()).Inc()
}

func (r *PrometheusRecorder) ObserveMentionLatency(k pool.Key, mode string, seconds float64) {
	r.mentionLatency.WithLabelValues(repoLabel(k), k.Phase.String(), mode).Observe(seconds)
}

func (r *PrometheusRecorder) ObserveTurnDuration(k pool.Key, mode string, seconds float64) {
	r.turnDuration.WithLabelValues(repoLabel(k), k.Phase.String(), mode).Observe(seconds)
}

func (r *PrometheusRecorder) OnTokenUsage(k pool.Key, kind string, n int64) {
	if n <= 0 {
		return
	}
	r.tokens.WithLabelValues(repoLabel(k), k.Phase.String(), kind).Add(float64(n))
}

// Verify at compile time that PrometheusRecorder satisfies the interface.
var _ pool.MetricsRecorder = (*PrometheusRecorder)(nil)
