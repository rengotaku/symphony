package web

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/config"
)

// ConfigStatusAPI serves GET /api/config/status — returns the current
// automatic-rollback state so the UI can display a banner when config was
// rolled back or is still on probation.
type ConfigStatusAPI struct{}

func (a *ConfigStatusAPI) register(r *gin.Engine) {
	r.GET("/api/config/status", a.getStatus)
}

func (a *ConfigStatusAPI) getStatus(c *gin.Context) {
	status, err := config.ReadConfigStatus()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, status)
}
