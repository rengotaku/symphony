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
// /healthz health endpoint, and an SPA fallback that delegates unmatched
// routes to the embedded static handler.
//
// API endpoints (#3 metrics, #4 SSE) attach to the same engine in later
// issues by adding routes before NoRoute.
func Routes(staticHandler http.Handler) http.Handler {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())

	r.GET("/healthz", healthz)

	r.NoRoute(gin.WrapH(staticHandler))

	return r
}

func healthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
