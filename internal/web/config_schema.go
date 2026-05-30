package web

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"symphony/internal/config"
)

// ConfigSchemaAPI exposes GET /api/config/schema — the field-level metadata
// catalogue (type, default, required) that the UI uses to render a dynamic
// config editor without knowing the TOML structure at compile time.
type ConfigSchemaAPI struct{}

// SchemaFieldResponse is the JSON shape of one field in the schema response.
type SchemaFieldResponse struct {
	Type        string `json:"type"`
	Default     any    `json:"default,omitempty"`
	Required    bool   `json:"required,omitempty"`
	EnvVar      string `json:"env_var,omitempty"`
	Description string `json:"description,omitempty"`
}

func (a *ConfigSchemaAPI) register(r *gin.Engine) {
	r.GET("/api/config/schema", a.getSchema)
}

func (a *ConfigSchemaAPI) getSchema(c *gin.Context) {
	out := make(map[string]SchemaFieldResponse, len(config.Schema))
	for key, meta := range config.Schema {
		out[key] = SchemaFieldResponse{
			Type:        string(meta.Type),
			Default:     meta.Default,
			Required:    meta.Required,
			EnvVar:      meta.EnvVar,
			Description: meta.Description,
		}
	}
	c.JSON(http.StatusOK, out)
}
