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
)

// Routes builds the HTTP handler stack: logger / recovery middleware, the
// /healthz health endpoint, the /api/metrics* + /api/runs* + /api/worktrees*
// + /api/sys-events + /api/journal + /api/config endpoints, and an SPA
// fallback that delegates unmatched routes to the embedded static handler.
//
// The Prometheus /metrics scrape endpoint deliberately does NOT live here:
// `symphony web` and `symphony daemon` run as separate processes, so a
// /metrics mounted on the web server would expose an empty registry while
// the daemon's PrometheusRecorder ticks counters into its own
// in-process DefaultRegisterer. The daemon hosts its own metrics
// listener (cmd/daemon.go startMetricsListener) on SYMPHONY_METRICS_ADDR.
//
// Any API struct may be nil for tests that only exercise a subset of the
// surface; production code passes populated structs from Run.
func Routes(staticHandler http.Handler, metricsAPI *MetricsAPI, runsAPI *RunsAPI, worktreesAPI *WorktreesAPI, issuesAPI *IssuesAPI, sysEventsAPI *SysEventsAPI, contextDocsAPI *ContextDocsAPI, detectionEventsAPI *DetectionEventsAPI, githubAPICallsAPI *GitHubAPICallsAPI, configAPI *ConfigAPI, journalAPI *JournalAPI, docsAPI *DocsAPI, worktreesGCAPI *WorktreesGCAPI, projectsAdminAPI *ProjectsAdminAPI) http.Handler {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())

	r.GET("/healthz", healthz)

	// Always-registered endpoints: no external deps.
	(&BuildInfoAPI{}).register(r)
	(&ConfigSchemaAPI{}).register(r)
	(&ConfigStatusAPI{}).register(r)

	if configAPI != nil {
		configAPI.register(r)
	}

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
	if contextDocsAPI != nil {
		contextDocsAPI.register(r)
	}
	if detectionEventsAPI != nil {
		detectionEventsAPI.register(r)
	}
	if githubAPICallsAPI != nil {
		githubAPICallsAPI.register(r)
	}
	if journalAPI != nil {
		journalAPI.register(r)
	}
	if docsAPI != nil {
		docsAPI.register(r)
	}
	if worktreesGCAPI != nil {
		worktreesGCAPI.register(r)
	}
	if projectsAdminAPI != nil {
		projectsAdminAPI.register(r)
	}

	r.NoRoute(gin.WrapH(staticHandler))

	return r
}

func healthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
