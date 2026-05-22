package observability

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// MetricsHandler returns an http.Handler that serves the Prometheus
// scrape exposition for the default registry. Mounted by the daemon
// (cmd/daemon.go startMetricsListener) on its own loopback port — the
// pool's PrometheusRecorder lives in the daemon process, so the
// `symphony web` process cannot serve a meaningful /metrics for it.
func MetricsHandler() http.Handler {
	return promhttp.Handler()
}
