package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/gin-gonic/gin"

	"symphony/internal/daemonsock"
	"symphony/internal/projects"
)

// ProjectDiscoverer is the subset of *projects.Client that ConfigProjectsAPI needs.
// Injected in tests to avoid real GitHub API calls.
type ProjectDiscoverer interface {
	DiscoverProject(ctx context.Context, projectURL string) (*projects.DiscoveredProject, error)
}

// ConfigProjectsAPI implements POST /api/config/projects.
//
// It accepts a project_url, discovers the project's node IDs via the GitHub
// GraphQL API, appends a [[projects]] block to config.toml, and notifies the
// daemon to reload the config.
type ConfigProjectsAPI struct {
	// ConfigPath is the absolute path to config.toml.
	ConfigPath string
	// SockPath is the daemon Unix socket path. Empty defaults to auto-resolve.
	SockPath string
	// Discoverer is the GitHub Projects GraphQL client. When nil, a real client
	// is created from GH_CLASSIC_TOKEN / GH_TOKEN env vars at request time.
	Discoverer ProjectDiscoverer
}

func (a *ConfigProjectsAPI) postAddProject(c *gin.Context) {
	var req struct {
		ProjectURL string `json:"project_url"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.ProjectURL) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "project_url is required"})
		return
	}

	discoverer := a.resolveDiscoverer(c)
	if discoverer == nil {
		return // response already written
	}

	dp, err := discoverer.DiscoverProject(c.Request.Context(), req.ProjectURL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "discover project: " + err.Error()})
		return
	}

	if err := a.checkConflict(req.ProjectURL, dp.ProjectID); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}

	if err := a.atomicAppend(req.ProjectURL, dp.ProjectID, dp.StatusFieldID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "write config: " + err.Error()})
		return
	}

	a.notifyDaemon(c.Request.Context())

	c.JSON(http.StatusOK, gin.H{
		"status": "ok",
		"project": gin.H{
			"project_url":     req.ProjectURL,
			"project_id":      dp.ProjectID,
			"status_field_id": dp.StatusFieldID,
		},
	})
}

// resolveDiscoverer returns the injected Discoverer or creates a real client
// from the environment token. Writes a 400 response and returns nil when no
// token is available and no Discoverer is injected.
func (a *ConfigProjectsAPI) resolveDiscoverer(c *gin.Context) ProjectDiscoverer {
	if a.Discoverer != nil {
		return a.Discoverer
	}
	token := os.Getenv("GH_CLASSIC_TOKEN")
	if token == "" {
		token = os.Getenv("GH_TOKEN")
	}
	if token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token not configured: set GH_CLASSIC_TOKEN or GH_TOKEN"})
		return nil
	}
	return projects.NewClient(token)
}

// checkConflict returns an error when adding this project would create an
// ambiguous or duplicate config:
//   - legacy top-level project_url / board_issue_url keys present
//   - a [[projects]] entry with the same project_id already exists
//   - a [[projects]] entry with the same project_url already exists
func (a *ConfigProjectsAPI) checkConflict(projectURL, projectID string) error {
	raw, err := os.ReadFile(a.ConfigPath)
	if os.IsNotExist(err) {
		return nil // fresh install — no conflict possible
	}
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	var tomlMap map[string]any
	if _, err := toml.Decode(string(raw), &tomlMap); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}

	// Reject legacy format: adding [[projects]] alongside legacy top-level keys
	// would make config ambiguous (config.extractProjectsFromToml returns an error).
	_, hasLegacyURL := tomlMap["project_url"]
	_, hasLegacyBoardURL := tomlMap["board_issue_url"]
	if hasLegacyURL || hasLegacyBoardURL {
		return fmt.Errorf("config uses legacy top-level project_url form; migrate to [[projects]] format before adding more projects")
	}

	existing, err := extractProjectEntries(tomlMap)
	if err != nil {
		return err
	}
	for _, e := range existing {
		if id, ok := e["project_id"].(string); ok && id == projectID {
			return fmt.Errorf("project_id %q already exists in config", projectID)
		}
		if url, ok := e["project_url"].(string); ok && url == projectURL {
			return fmt.Errorf("project_url %q already exists in config", projectURL)
		}
	}
	return nil
}

// extractProjectEntries returns the raw [[projects]] entries from a parsed TOML map.
// Returns nil when no "projects" key is present.
func extractProjectEntries(tomlMap map[string]any) ([]map[string]any, error) {
	rawProjects, ok := tomlMap["projects"]
	if !ok {
		return nil, nil
	}
	switch v := rawProjects.(type) {
	case []map[string]any:
		return v, nil
	case []any:
		entries := make([]map[string]any, 0, len(v))
		for _, item := range v {
			e, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("projects entry is not a table: %T", item)
			}
			entries = append(entries, e)
		}
		return entries, nil
	default:
		return nil, fmt.Errorf("projects: unexpected type %T", rawProjects)
	}
}

// atomicAppend appends a new [[projects]] block to config.toml atomically
// using a temp-file-then-rename strategy.
func (a *ConfigProjectsAPI) atomicAppend(projectURL, projectID, statusFieldID string) error {
	existing, err := os.ReadFile(a.ConfigPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read existing config: %w", err)
	}

	block := formatProjectBlock(projectURL, projectID, statusFieldID)

	var content []byte
	if len(existing) > 0 {
		if strings.HasSuffix(string(existing), "\n") {
			content = append(existing, []byte(block)...)
		} else {
			content = append(existing, '\n')
			content = append(content, []byte(block)...)
		}
	} else {
		content = []byte(block)
	}

	dir := filepath.Dir(a.ConfigPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".config.toml.tmp.*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()

	_, writeErr := tmp.Write(content)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if writeErr != nil {
			return fmt.Errorf("write temp file: %w", writeErr)
		}
		return fmt.Errorf("close temp file: %w", closeErr)
	}

	if err := os.Rename(tmpPath, a.ConfigPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// formatProjectBlock returns a TOML [[projects]] block for the given entry.
// Uses %q formatting which produces valid TOML basic string literals.
func formatProjectBlock(projectURL, projectID, statusFieldID string) string {
	var sb strings.Builder
	sb.WriteString("[[projects]]\n")
	sb.WriteString(fmt.Sprintf("project_url = %q\n", projectURL))
	sb.WriteString(fmt.Sprintf("project_id = %q\n", projectID))
	sb.WriteString(fmt.Sprintf("status_field_id = %q\n", statusFieldID))
	return sb.String()
}

// notifyDaemon sends a shutdown signal to the daemon so it restarts with the
// updated config. Errors are intentionally ignored — a missing or unresponsive
// daemon is non-fatal; the new config will be read on the next daemon start.
func (a *ConfigProjectsAPI) notifyDaemon(ctx context.Context) {
	sockPath := a.SockPath
	if sockPath == "" {
		var err error
		sockPath, err = daemonsock.DefaultSocketPath()
		if err != nil {
			return
		}
	}
	_ = daemonsock.RequestShutdown(ctx, sockPath)
}
