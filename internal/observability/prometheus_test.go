package observability

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/runner/pool"
)

// keyQA / keyReview are the two phase variants exercised by the table-tests
// below. Both share the same owner/repo so a phase-filtered query proves the
// `phase` label is the one that splits the series.
var (
	keyQA = pool.Key{
		Owner:       "rengotaku",
		Repo:        "symphony",
		IssueNumber: 223,
		Phase:       pool.PhaseQA,
	}
	keyReview = pool.Key{
		Owner:       "rengotaku",
		Repo:        "symphony",
		IssueNumber: 223,
		Phase:       pool.PhaseReview,
	}
)

// newIsolatedRecorder builds a recorder against a fresh registry so each
// test starts with zero counters and the parallel runs don't share state.
func newIsolatedRecorder(t *testing.T) (*PrometheusRecorder, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	r := NewPrometheusRecorderWith(reg)
	return r, reg
}

// TestPrometheusRecorder_HitAndMissCarryPhase asserts the two split-by-phase
// counters that are the headline metric of #223. A qa hit must NOT increment
// the review counter, and vice versa — that's the entire point of the phase
// label.
func TestPrometheusRecorder_HitAndMissCarryPhase(t *testing.T) {
	r, _ := newIsolatedRecorder(t)

	r.OnPoolHit(keyQA)
	r.OnPoolHit(keyQA)
	r.OnPoolHit(keyReview)
	r.OnPoolMiss(keyQA, "cold_start")
	r.OnPoolMiss(keyReview, "fallback")
	r.OnPoolMiss(keyReview, "circuit_breaker")

	assert.Equal(t, 2.0, testutil.ToFloat64(r.hit.WithLabelValues("rengotaku/symphony", "qa")),
		"qa hit must equal 2")
	assert.Equal(t, 1.0, testutil.ToFloat64(r.hit.WithLabelValues("rengotaku/symphony", "review")),
		"review hit must equal 1 (qa increments must NOT leak into review)")
	assert.Equal(t, 1.0, testutil.ToFloat64(r.miss.WithLabelValues("rengotaku/symphony", "qa", "cold_start")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.miss.WithLabelValues("rengotaku/symphony", "review", "fallback")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.miss.WithLabelValues("rengotaku/symphony", "review", "circuit_breaker")))
}

// TestPrometheusRecorder_WarmAndDestroyDriveActiveGauge asserts the
// symphony_pool_active gauge tracks warm/destroy as a balanced pair. The
// gauge is the dashboard signal for "how many sticky claude processes are
// alive right now"; a leak would manifest as a never-decreasing value.
func TestPrometheusRecorder_WarmAndDestroyDriveActiveGauge(t *testing.T) {
	r, _ := newIsolatedRecorder(t)

	r.OnPoolWarmed(keyQA)
	r.OnPoolWarmed(keyQA)
	r.OnPoolWarmed(keyReview)
	assert.Equal(t, 2.0, testutil.ToFloat64(r.active.WithLabelValues("qa")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.active.WithLabelValues("review")))

	r.OnPoolDestroyed(keyQA, "idle-timeout")
	r.OnPoolDestroyed(keyReview, "manager-close")
	assert.Equal(t, 1.0, testutil.ToFloat64(r.active.WithLabelValues("qa")))
	assert.Equal(t, 0.0, testutil.ToFloat64(r.active.WithLabelValues("review")))

	// The warmed/destroyed counters survive across the gauge swing — they
	// are absolute history, not state.
	assert.Equal(t, 2.0, testutil.ToFloat64(r.warmed.WithLabelValues("rengotaku/symphony", "qa")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.destroyed.WithLabelValues("rengotaku/symphony", "qa", "idle-timeout")))
}

// TestPrometheusRecorder_RestartBucketsCarryReason asserts the four restart
// reasons from #223 are tracked as distinct series, so the dashboard can
// answer "what fraction of restarts came from mode-switch vs token-budget?".
func TestPrometheusRecorder_RestartBucketsCarryReason(t *testing.T) {
	r, _ := newIsolatedRecorder(t)

	r.OnPoolRestart(keyQA, "mode_switch")
	r.OnPoolRestart(keyQA, "mode_switch")
	r.OnPoolRestart(keyQA, "token_threshold")
	r.OnPoolRestart(keyReview, "health_check_failure")
	r.OnPoolRestart(keyReview, "status_transition")

	assert.Equal(t, 2.0, testutil.ToFloat64(r.restart.WithLabelValues("rengotaku/symphony", "qa", "mode_switch")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.restart.WithLabelValues("rengotaku/symphony", "qa", "token_threshold")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.restart.WithLabelValues("rengotaku/symphony", "review", "health_check_failure")))
	assert.Equal(t, 1.0, testutil.ToFloat64(r.restart.WithLabelValues("rengotaku/symphony", "review", "status_transition")))
}

// TestPrometheusRecorder_LatencyHistograms asserts the two histograms get
// observations and that the count is what we expect. Histogram sums are
// trickier to assert precisely (each bucket's accounting can vary) but the
// observation count + sum cover the cases we care about.
func TestPrometheusRecorder_LatencyHistograms(t *testing.T) {
	r, reg := newIsolatedRecorder(t)

	r.ObserveMentionLatency(keyQA, "qa", 0.5)
	r.ObserveMentionLatency(keyQA, "qa", 1.2)
	r.ObserveTurnDuration(keyQA, "qa", 0.4)

	mf := gather(t, reg)
	assertHistogramCount(t, mf, "symphony_pool_mention_latency_seconds", 2)
	assertHistogramCount(t, mf, "symphony_pool_turn_duration_seconds", 1)
}

// TestPrometheusRecorder_TokenUsageSkipsZero asserts the recorder skips
// zero-token observations. usage parsing returns zero for fields claude
// did not populate; emitting a zero increment would still create an
// otherwise-empty series and bloat the registry for no analytical gain.
func TestPrometheusRecorder_TokenUsageSkipsZero(t *testing.T) {
	r, reg := newIsolatedRecorder(t)

	r.OnTokenUsage(keyQA, "input", 100)
	r.OnTokenUsage(keyQA, "output", 50)
	r.OnTokenUsage(keyQA, "cache_read", 0)      // must NOT create a series
	r.OnTokenUsage(keyQA, "cache_creation", -5) // negatives are skipped too

	assert.Equal(t, 100.0, testutil.ToFloat64(r.tokens.WithLabelValues("rengotaku/symphony", "qa", "input")))
	assert.Equal(t, 50.0, testutil.ToFloat64(r.tokens.WithLabelValues("rengotaku/symphony", "qa", "output")))

	// cache_read / cache_creation should not appear at all.
	mf := gather(t, reg)
	for _, fam := range mf {
		if fam.GetName() != "symphony_pool_token_usage_total" {
			continue
		}
		for _, m := range fam.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "kind" {
					require.NotEqual(t, "cache_read", lp.GetValue(),
						"zero-token observation must not create a cache_read series")
					require.NotEqual(t, "cache_creation", lp.GetValue(),
						"negative-token observation must not create a cache_creation series")
				}
			}
		}
	}
}

// TestPrometheusRecorder_CircuitBreakerOnlyOnOpen asserts the breaker
// counter increments solely on the CLOSED→OPEN / HALF_OPEN→OPEN
// transitions the pool calls OnCircuitBreakerOpened for. The semantics
// matter: a per-rejection counter would be much noisier and bias the
// dashboard against the breaker as a corrective tool.
func TestPrometheusRecorder_CircuitBreakerOnlyOnOpen(t *testing.T) {
	r, _ := newIsolatedRecorder(t)

	r.OnCircuitBreakerOpened(keyQA)
	r.OnCircuitBreakerOpened(keyReview)
	r.OnCircuitBreakerOpened(keyReview)

	assert.Equal(t, 1.0, testutil.ToFloat64(r.breaker.WithLabelValues("rengotaku/symphony", "qa")))
	assert.Equal(t, 2.0, testutil.ToFloat64(r.breaker.WithLabelValues("rengotaku/symphony", "review")))
}

// TestPrometheusRecorder_HandlerExposesSeries proves the /metrics endpoint
// payload includes our series after observations. This is the "can
// Prometheus actually scrape it?" smoke test — without this we'd find out
// at scrape time that a collector wasn't registered.
func TestPrometheusRecorder_HandlerExposesSeries(t *testing.T) {
	r, reg := newIsolatedRecorder(t)
	r.OnPoolHit(keyQA)
	r.OnPoolMiss(keyReview, "fallback")

	// We don't call the Gin handler here — the same series is what the
	// promhttp.Handler() in MetricsHandler() serves. testutil.GatherAndCount
	// covers the registration path.
	count, err := testutil.GatherAndCount(reg, "symphony_pool_hit_total", "symphony_pool_miss_total")
	require.NoError(t, err)
	assert.Equal(t, 2, count, "both hit and miss series must be discoverable via the registry")
}
