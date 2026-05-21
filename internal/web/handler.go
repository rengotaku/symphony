// Package web implements the `symphony web` subcommand's HTTP server.
//
// Structure mirrors rengotaku/my-boilerplate go-react-spa: a gin-based router
// that serves API endpoints under their own paths and falls back to the
// embedded React SPA (internal/static) for unknown routes, enabling SPA
// history routing on hard refresh.
package web

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/observability"
)

// Routes builds the HTTP handler stack: logger / recovery middleware, the
// /healthz health endpoint, the /api/metrics* + /api/runs* + /api/worktrees*
// + /api/sys-events endpoints, and an SPA fallback that delegates unmatched
// routes to the embedded static handler.
//
// Any API struct may be nil for tests that only exercise a subset of the
// surface; production code passes populated structs from Run.
func Routes(staticHandler http.Handler, metricsAPI *MetricsAPI, runsAPI *RunsAPI, worktreesAPI *WorktreesAPI, issuesAPI *IssuesAPI, sysEventsAPI *SysEventsAPI) http.Handler {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())

	r.GET("/healthz", healthz)

	// #223: Prometheus scrape endpoint. Backed by the default registry so
	// any package that registers a collector via prometheus.DefaultRegisterer
	// — the daemon's observability.NewPrometheusRecorder() does — shows up
	// here without further wiring. localhost-only because the bind addr is
	// already restricted to loopback (validateAddr).
	r.GET("/metrics", observability.MetricsHandler())

	if metricsAPI != nil {
		metricsAPI.register(r)
	}
	if runsAPI != nil {
		runsAPI.register(r)
	}
	if worktreesAPI != nil {
		worktreesAPI.register(r)
	}
	if issuesAPI != nil {
		issuesAPI.register(r)
	}
	if sysEventsAPI != nil {
		sysEventsAPI.register(r)
	}

	r.NoRoute(gin.WrapH(staticHandler))

	return r
}

func healthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
