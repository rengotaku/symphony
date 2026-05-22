package observability

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

// gather collects all metric families from the registry. Helper because
// every histogram assertion needs the same plumbing.
func gather(t *testing.T, reg *prometheus.Registry) []*dto.MetricFamily {
	t.Helper()
	mf, err := reg.Gather()
	require.NoError(t, err)
	return mf
}

// assertHistogramCount sums sample counts across all label combinations for
// the named histogram family. Per-label assertions would be brittle (the
// buckets are aggregated) so the test asserts the count across all series —
// the test only feeds one label set per case so the rollup is equivalent.
func assertHistogramCount(t *testing.T, mf []*dto.MetricFamily, name string, want uint64) {
	t.Helper()
	for _, fam := range mf {
		if fam.GetName() != name {
			continue
		}
		var got uint64
		for _, m := range fam.GetMetric() {
			if h := m.GetHistogram(); h != nil {
				got += h.GetSampleCount()
			}
		}
		require.Equal(t, want, got, "histogram %q sample count", name)
		return
	}
	t.Fatalf("histogram %q not found in registry", name)
}
