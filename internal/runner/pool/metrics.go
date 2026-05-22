package pool

// MetricsRecorder is the observability sink the pool package writes its
// lifecycle and dispatch events to. The pool package stays
// observability-agnostic: it knows nothing about Prometheus, OpenTelemetry,
// or whichever backend is wired in. Callers inject a concrete recorder via
// ManagerConfig.Metrics; the production wiring lives in
// internal/observability.
//
// All methods must be safe for concurrent use — pool worker goroutines, the
// idle sweeper, and the dispatcher fan out and may all hit the recorder at
// once. Implementations should also be cheap on the hot path; a metric
// increment that takes longer than the work being measured is
// counterproductive.
type MetricsRecorder interface {
	// OnPoolWarmed fires when a fresh pool is added to the Manager map.
	OnPoolWarmed(key Key)

	// OnPoolDestroyed fires after a pool's Process.Close has returned,
	// regardless of cause. reason is the destroy reason string passed to
	// destroy() — "lru-evict", "idle-timeout", "max-process-age",
	// "manager-close", "mode-switch", "issue-close",
	// "process died before reuse", "async-warm-replace".
	OnPoolDestroyed(key Key, reason string)

	// OnPoolRestart fires when a destroy is part of a deliberate
	// replacement (mode-switch, process-died, max-process-age
	// token-budget bound). Distinct from OnPoolDestroyed because not
	// every destroy is operationally interesting as a "restart" — idle
	// eviction, LRU, and issue-close are not (they have no planned
	// replacement).
	//
	// reason ∈ {"mode_switch", "health_check_failure",
	// "token_threshold"}.
	OnPoolRestart(key Key, reason string)

	// OnPoolHit fires when DispatchWithFallback served the turn from the
	// pool's existing worker (DispatchSourcePool).
	OnPoolHit(key Key)

	// OnPoolMiss fires when DispatchWithFallback fell through to the
	// FallbackFunc, with reason ∈ {"cold_start", "fallback",
	// "circuit_breaker"}.
	//   - cold_start: pool was Absent (first mention on the key)
	//   - fallback: pool was Dying/Dead, or died mid-turn
	//   - circuit_breaker: breaker OPEN, fallback also skipped
	OnPoolMiss(key Key, reason string)

	// ObserveMentionLatency records the wall-clock seconds from
	// dispatcher entry to the first assistant text being available to
	// post. The dispatcher computes this; the recorder just stores the
	// histogram observation.
	ObserveMentionLatency(key Key, mode string, seconds float64)

	// ObserveTurnDuration records the wall-clock seconds the pool
	// (or fallback) spent producing the response. Always ≤ mention
	// latency; the delta is "everything else the dispatcher did".
	ObserveTurnDuration(key Key, mode string, seconds float64)

	// OnCircuitBreakerOpened fires on the CLOSED→OPEN and HALF_OPEN→OPEN
	// transitions; not on every breaker-rejected attempt. Per #223 the
	// metric is `symphony_pool_circuit_breaker_total{repo,phase}`.
	OnCircuitBreakerOpened(key Key)

	// OnTokenUsage fires once per turn the recorder receives a non-zero
	// usage breakdown. kind ∈ {"input", "output", "cache_creation",
	// "cache_read"}. The dispatcher parses Result.RawResult via
	// metrics.ParseUsage and forwards each non-zero kind separately so
	// the counter increments are atomic per kind.
	OnTokenUsage(key Key, kind string, n int64)
}

// NoopMetricsRecorder is the zero-cost default. Used when no observability
// backend is wired (unit tests that don't care about metrics, the daemon
// startup path before the recorder is constructed).
type NoopMetricsRecorder struct{}

func (NoopMetricsRecorder) OnPoolWarmed(Key)                           {}
func (NoopMetricsRecorder) OnPoolDestroyed(Key, string)                {}
func (NoopMetricsRecorder) OnPoolRestart(Key, string)                  {}
func (NoopMetricsRecorder) OnPoolHit(Key)                              {}
func (NoopMetricsRecorder) OnPoolMiss(Key, string)                     {}
func (NoopMetricsRecorder) ObserveMentionLatency(Key, string, float64) {}
func (NoopMetricsRecorder) ObserveTurnDuration(Key, string, float64)   {}
func (NoopMetricsRecorder) OnCircuitBreakerOpened(Key)                 {}
func (NoopMetricsRecorder) OnTokenUsage(Key, string, int64)            {}
