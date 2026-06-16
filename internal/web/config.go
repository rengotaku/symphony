package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gin-gonic/gin"

	"symphony/internal/config"
	"symphony/internal/daemonsock"
)

// ConfigAPI implements GET /api/config and POST /api/config.
//
//   - GET  returns the currently effective config as a flat JSON map (suitable
//     for pre-populating the UI config editor).
//   - POST validates the submitted flat map, backs up the existing config.toml,
//     atomically writes the new config, creates a .pending rollback marker,
//     notifies the daemon to shutdown, returns 200 OK, and then self-exits so
//     systemd can restart both processes with the new config.
type ConfigAPI struct {
	// ConfigPath is the absolute path to config.toml.
	ConfigPath string
	// SockPath is the daemon Unix socket path. Empty means auto-resolve via
	// daemonsock.DefaultSocketPath() at request time (production default).
	SockPath string
	// exitFunc is called with os.Exit semantics after the response is flushed.
	// Nil defaults to os.Exit. Inject a no-op in tests.
	exitFunc func(int)
	// Projects handles POST /api/config/projects (add project from URL).
	// Nil disables the endpoint.
	Projects *ConfigProjectsAPI
}

func (a *ConfigAPI) register(r *gin.Engine) {
	g := r.Group("/api/config")
	g.GET("", a.getConfig)
	g.POST("", a.postConfig)
	if a.Projects != nil {
		g.POST("/projects", a.Projects.postAddProject)
	}
}

func (a *ConfigAPI) doExit(code int) {
	if a.exitFunc != nil {
		a.exitFunc(code)
		return
	}
	os.Exit(code)
}

// getConfig returns the currently effective config as a flat JSON map.
// Uses LoadRaw so it works even when required env vars (e.g. GH_CLASSIC_TOKEN)
// are absent — the UI needs to be able to display the config to let the user
// fill in missing required fields.
// The response also includes "projects" as a JSON array of project objects.
func (a *ConfigAPI) getConfig(c *gin.Context) {
	cfg, err := config.LoadRaw(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("load config: %s", err)})
		return
	}
	all := cfg.All()
	all["projects"] = config.ProjectsToRaw(cfg.Projects())
	c.JSON(http.StatusOK, all)
}

// postConfig validates the submitted config map, backs up the existing
// config.toml (atomic rename), atomically writes the new config, creates a
// config.toml.pending marker, notifies the daemon, returns 200 OK, then exits.
func (a *ConfigAPI) postConfig(c *gin.Context) {
	var input map[string]any
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON: " + err.Error()})
		return
	}

	// 1. Validate and coerce input against schema.
	validated, err := validateConfig(input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "validation failed: " + err.Error()})
		return
	}

	configPath := a.ConfigPath
	backupPath := configPath + ".bk"
	pendingPath := configPath + ".pending"

	// 2. Backup: atomic rename existing config.toml → config.toml.bk.
	// IsNotExist means no existing config — skip backup (not an error).
	if err := os.Rename(configPath, backupPath); err != nil && !os.IsNotExist(err) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "backup failed: " + err.Error()})
		return
	}

	// 3. Write new config via temp file → atomic rename.
	dir := filepath.Dir(configPath)
	tmpFile, err := os.CreateTemp(dir, ".config.toml.tmp.*")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create temp file: " + err.Error()})
		return
	}
	tmpPath := tmpFile.Name()

	nested := unflattenForTOML(validated)
	encodeErr := toml.NewEncoder(tmpFile).Encode(nested)
	closeErr := tmpFile.Close()
	if encodeErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		msg := "encode config"
		if closeErr != nil {
			msg = "flush config"
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": msg + ": " + fmt.Sprintf("%v", encodeErr)})
		return
	}
	if err := os.Rename(tmpPath, configPath); err != nil {
		_ = os.Remove(tmpPath)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "write config: " + err.Error()})
		return
	}

	// 4. Create config.toml.pending marker with ISO8601 timestamp.
	ts := time.Now().UTC().Format(time.RFC3339)
	if err := os.WriteFile(pendingPath, []byte(ts), 0o644); err != nil {
		slog.WarnContext(c.Request.Context(), "config api: create pending marker", "err", err)
	}

	// 5. Notify daemon to shutdown. Failure is non-fatal — daemon may already
	// be down or restarting.
	a.notifyDaemon(c.Request.Context())

	// 6. Return 200 OK, flush, then exit after 200ms so the response is sent.
	c.JSON(http.StatusOK, gin.H{"status": "ok", "restarting": true})
	c.Writer.Flush()

	go func() {
		time.Sleep(200 * time.Millisecond)
		a.doExit(0)
	}()
}

// notifyDaemon sends POST /shutdown to the daemon socket. Errors are logged
// as warnings and do not abort the self-restart flow.
func (a *ConfigAPI) notifyDaemon(ctx context.Context) {
	sockPath := a.SockPath
	if sockPath == "" {
		var err error
		sockPath, err = daemonsock.DefaultSocketPath()
		if err != nil {
			slog.WarnContext(ctx, "config api: resolve socket path", "err", err)
			return
		}
	}
	if err := daemonsock.RequestShutdown(ctx, sockPath); err != nil {
		slog.WarnContext(ctx, "config api: daemon shutdown notification failed", "err", err)
	}
}

// validateConfig checks the flat JSON map against config.Schema.
// Returns a flat map with proper Go types (durations as time.Duration, etc.)
// or an error describing which field failed validation.
// The special "projects" key is handled via an independent validation path
// (not in config.Schema) and stored as []map[string]any ready for TOML encoding.
func validateConfig(input map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(input))

	// Handle "projects" separately — it's an array-of-tables, not in config.Schema.
	if rawProjects, ok := input["projects"]; ok {
		projects, err := validateProjectsInput(rawProjects)
		if err != nil {
			return nil, fmt.Errorf("projects: %w", err)
		}
		// Only include non-empty projects in output to avoid writing "projects = []" to TOML.
		if len(projects) > 0 {
			out["projects"] = projects
		}
	}

	for key, val := range input {
		if key == "projects" {
			continue // already handled above
		}
		meta, ok := config.Schema[key]
		if !ok {
			return nil, fmt.Errorf("unknown config key: %q", key)
		}
		coerced, err := coerceJSONValue(val, meta.Type)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", key, err)
		}
		out[key] = coerced
	}
	// Check that required fields are present: either in the POST body or
	// covered by the currently-set env var.
	for key, meta := range config.Schema {
		if !meta.Required {
			continue
		}
		_, inBody := out[key]
		envCovered := meta.EnvVar != "" && os.Getenv(meta.EnvVar) != ""
		if !inBody && !envCovered {
			return nil, fmt.Errorf("missing required field %q (set env var %s or include in request)", key, meta.EnvVar)
		}
		if inBody {
			if s, ok := out[key].(string); ok && s == "" {
				return nil, fmt.Errorf("required field %q must not be empty", key)
			}
		}
	}
	return out, nil
}

// validateProjectsInput validates the JSON-decoded projects array.
// Returns []map[string]any ready for TOML [[projects]] encoding.
func validateProjectsInput(raw any) ([]map[string]any, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("expected array, got %T", raw)
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("[%d]: expected object, got %T", i, item)
		}
		validated, err := validateProjectEntry(entry, i)
		if err != nil {
			return nil, err
		}
		out = append(out, validated)
	}
	return out, nil
}

// validateProjectEntry validates and coerces one project table entry.
func validateProjectEntry(entry map[string]any, idx int) (map[string]any, error) {
	out := make(map[string]any)

	// project_url (required)
	rawURL, ok := entry["project_url"]
	if !ok {
		return nil, fmt.Errorf("[%d]: project_url is required", idx)
	}
	url, ok := rawURL.(string)
	if !ok {
		return nil, fmt.Errorf("[%d]: project_url must be a string, got %T", idx, rawURL)
	}
	if strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("[%d]: project_url must not be empty", idx)
	}
	out["project_url"] = url

	// board_issue_url (optional string)
	if v, ok := entry["board_issue_url"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("[%d]: board_issue_url must be a string, got %T", idx, v)
		}
		if s != "" {
			out["board_issue_url"] = s
		}
	}

	// repos (optional []string)
	if v, ok := entry["repos"]; ok {
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("[%d]: repos must be an array, got %T", idx, v)
		}
		repos := make([]string, 0, len(arr))
		for j, item := range arr {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("[%d]: repos[%d] must be a string, got %T", idx, j, item)
			}
			repos = append(repos, s)
		}
		if len(repos) > 0 {
			out["repos"] = repos
		}
	}

	// project_id (optional string)
	if v, ok := entry["project_id"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("[%d]: project_id must be a string, got %T", idx, v)
		}
		if s != "" {
			out["project_id"] = s
		}
	}

	// status_field_id (optional string)
	if v, ok := entry["status_field_id"]; ok {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("[%d]: status_field_id must be a string, got %T", idx, v)
		}
		if s != "" {
			out["status_field_id"] = s
		}
	}

	return out, nil
}

// coerceJSONValue converts a JSON-decoded value to the Go type for ft.
// JSON numbers decode to float64, so int/int64 fields handle float64 input.
func coerceJSONValue(val any, ft config.FieldType) (any, error) {
	switch ft {
	case config.FieldTypeString:
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("expected string, got %T", val)
		}
		return s, nil
	case config.FieldTypeBool:
		b, ok := val.(bool)
		if !ok {
			return nil, fmt.Errorf("expected bool, got %T", val)
		}
		return b, nil
	case config.FieldTypeInt:
		switch n := val.(type) {
		case float64:
			return int(n), nil
		case int:
			return n, nil
		case int64:
			return int(n), nil
		}
		return nil, fmt.Errorf("expected number, got %T", val)
	case config.FieldTypeInt64:
		switch n := val.(type) {
		case float64:
			return int64(n), nil
		case int64:
			return n, nil
		case int:
			return int64(n), nil
		}
		return nil, fmt.Errorf("expected number, got %T", val)
	case config.FieldTypeDuration:
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("expected duration string, got %T", val)
		}
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid duration %q: must be a positive Go duration (e.g. \"30s\", \"5m\")", s)
		}
		return d, nil
	case config.FieldTypeStringSlice:
		arr, ok := val.([]any)
		if !ok {
			return nil, fmt.Errorf("expected array, got %T", val)
		}
		out := make([]string, 0, len(arr))
		for i, item := range arr {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("element %d: expected string, got %T", i, item)
			}
			out = append(out, s)
		}
		return out, nil
	case config.FieldTypeIntSlice:
		arr, ok := val.([]any)
		if !ok {
			return nil, fmt.Errorf("expected array, got %T", val)
		}
		out := make([]int, 0, len(arr))
		for i, item := range arr {
			n, ok := item.(float64)
			if !ok {
				return nil, fmt.Errorf("element %d: expected number, got %T", i, item)
			}
			out = append(out, int(n))
		}
		return out, nil
	case config.FieldTypeStringMap:
		m, ok := val.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected object, got %T", val)
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("map value for key %q: expected string, got %T", k, v)
			}
			out[k] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown field type %q", ft)
}

// unflattenForTOML converts the flat validated map (with time.Duration values)
// to a nested map suitable for TOML encoding. Duration values are serialised
// as strings (e.g. "30m0s") to match what the TOML loader expects.
func unflattenForTOML(flat map[string]any) map[string]any {
	result := make(map[string]any)
	for key, val := range flat {
		// Duration is not a TOML native type — serialise as string.
		if d, ok := val.(time.Duration); ok {
			val = d.String()
		}
		setNestedKey(result, key, val)
	}
	return result
}

// setNestedKey sets a dotted key path inside a nested map[string]any,
// creating intermediate maps as needed.
func setNestedKey(m map[string]any, key string, val any) {
	dot := strings.Index(key, ".")
	if dot < 0 {
		m[key] = val
		return
	}
	section, rest := key[:dot], key[dot+1:]
	child, _ := m[section].(map[string]any)
	if child == nil {
		child = make(map[string]any)
	}
	setNestedKey(child, rest, val)
	m[section] = child
}
