package observability

import (
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// MetricsHandler returns a Gin handler that serves the Prometheus scrape
// endpoint backed by the default registry. Mount via:
//
//	r.GET("/metrics", observability.MetricsHandler())
//
// Symphony's existing Gin server (internal/web) is the natural host — it
// already serves the dashboard JSON API on the same port, and Prometheus
// can scrape both without an additional listener.
func MetricsHandler() gin.HandlerFunc {
	h := promhttp.Handler()
	return func(c *gin.Context) {
		h.ServeHTTP(c.Writer, c.Request)
	}
}
