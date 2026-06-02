package observability

import (
	"github.com/prometheus/client_golang/prometheus"
)

// BackfillRecorder records issue-worktree backfill metrics via Prometheus.
// It satisfies bot.BackfillObserver so cmd/daemon.go can wire it without
// importing the observability package from inside bot.
type BackfillRecorder struct {
	runsTotal     *prometheus.CounterVec
	insertedTotal prometheus.Counter
}

// NewBackfillRecorder constructs a recorder and registers all collectors
// with the default Prometheus registry. Most callers should use this.
func NewBackfillRecorder() *BackfillRecorder {
	return NewBackfillRecorderWith(prometheus.DefaultRegisterer)
}

// NewBackfillRecorderWith constructs a recorder against the supplied
// registerer. Tests use this with a fresh prometheus.NewRegistry() to keep
// collector state isolated across cases.
func NewBackfillRecorderWith(reg prometheus.Registerer) *BackfillRecorder {
	r := &BackfillRecorder{
		runsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "symphony_backfill_runs_total",
			Help: "Number of issue-worktree backfill runs, labelled by trigger (startup/runner/sweep).",
		}, []string{"trigger"}),

		insertedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "symphony_backfill_inserted_total",
			Help: "Total number of bot_issue_worktrees rows inserted across all backfill runs.",
		}),
	}
	reg.MustRegister(r.runsTotal, r.insertedTotal)
	return r
}

// ObserveBackfillRun increments the runs counter (labelled by trigger) and
// adds inserted to the inserted counter. Implements bot.BackfillObserver.
func (r *BackfillRecorder) ObserveBackfillRun(trigger string, inserted int) {
	r.runsTotal.WithLabelValues(trigger).Inc()
	if inserted > 0 {
		r.insertedTotal.Add(float64(inserted))
	}
}
