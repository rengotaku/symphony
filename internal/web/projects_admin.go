package web

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/projects"
)

// projectsAdminClient is the subset of *projects.Client used by ProjectsAdminAPI.
// The interface enables test doubles.
type projectsAdminClient interface {
	GetStatusFieldOptions(ctx context.Context, fieldID string) ([]projects.StatusFieldOption, error)
	UpdateStatusFieldOptions(ctx context.Context, projectID, fieldID string, options []projects.StatusFieldOption) ([]projects.StatusFieldOption, error)
}

// ProjectsAdminAPI handles /api/projects/* admin endpoints.
//
//   - GET  /api/projects/status-field-options       — current options + descriptions
//   - POST /api/projects/update-status-descriptions — apply canonical descriptions (idempotent)
type ProjectsAdminAPI struct {
	Client    projectsAdminClient
	ProjectID string
	FieldID   string
}

func (a *ProjectsAdminAPI) register(r *gin.Engine) {
	g := r.Group("/api/projects")
	g.GET("/status-field-options", a.getStatusFieldOptions)
	g.POST("/update-status-descriptions", a.updateStatusDescriptions)
}

type statusFieldOptionRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type statusFieldOptionsResponse struct {
	Options []statusFieldOptionRow `json:"options"`
}

type updatedOptionRow struct {
	Name    string `json:"name"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Changed bool   `json:"changed"`
	Skipped bool   `json:"skipped"`
}

type updateDescriptionsResponse struct {
	Changed int                `json:"changed"`
	Noop    int                `json:"noop"`
	Options []updatedOptionRow `json:"options"`
}

// getStatusFieldOptions handles GET /api/projects/status-field-options.
func (a *ProjectsAdminAPI) getStatusFieldOptions(c *gin.Context) {
	opts, err := a.Client.GetStatusFieldOptions(c.Request.Context(), a.FieldID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	rows := make([]statusFieldOptionRow, len(opts))
	for i, o := range opts {
		rows[i] = statusFieldOptionRow{ID: o.ID, Name: o.Name, Color: o.Color, Description: o.Description}
	}
	c.JSON(http.StatusOK, statusFieldOptionsResponse{Options: rows})
}

// updateStatusDescriptions handles POST /api/projects/update-status-descriptions.
// Fetches current options, applies TargetStatusDescriptions, and calls
// UpdateStatusFieldOptions only when at least one description changed.
// Idempotent: running twice returns changed=0 on the second call.
func (a *ProjectsAdminAPI) updateStatusDescriptions(c *gin.Context) {
	ctx := c.Request.Context()

	current, err := a.Client.GetStatusFieldOptions(ctx, a.FieldID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}

	// Discussion and Tasks are scheduled for removal; don't set their descriptions.
	skip := map[string]bool{"Discussion": true, "Tasks": true}

	rows := make([]updatedOptionRow, 0, len(current))
	updated := make([]projects.StatusFieldOption, len(current))
	changedCount, noopCount := 0, 0

	for i, o := range current {
		target, hasTarget := projects.TargetStatusDescriptions[o.Name]
		row := updatedOptionRow{Name: o.Name, Before: o.Description}

		switch {
		case skip[o.Name] || !hasTarget:
			row.Skipped = true
			updated[i] = o
		case o.Description == target:
			row.After = target
			noopCount++
			updated[i] = o
		default:
			row.After = target
			row.Changed = true
			changedCount++
			updated[i] = projects.StatusFieldOption{ID: o.ID, Name: o.Name, Color: o.Color, Description: target}
		}
		rows = append(rows, row)
	}

	if changedCount > 0 {
		if _, err := a.Client.UpdateStatusFieldOptions(ctx, a.ProjectID, a.FieldID, updated); err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusOK, updateDescriptionsResponse{Changed: changedCount, Noop: noopCount, Options: rows})
}
