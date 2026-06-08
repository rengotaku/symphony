// Package config loads runtime configuration from environment and config file.
package config

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	ProjectID     = "PVT_kwHOADGAFs4BWfYu"
	StatusFieldID = "PVTSSF_lAHOADGAFs4BWfYuzhRzN14"

	StatusBacklog    = "132beccd"
	StatusDiscussion = "4cc7ec45"
	StatusTasks      = "ecacfb03"
	StatusReady      = "61e5a76f"
	StatusInProgress = "9df55632"
	StatusInReview   = "5f7caced"
	StatusDone       = "efec2bce"
	StatusFailed     = "4d0d86c3"
	// StatusCommands is the Project v2 Status option ID for "Commands".
	StatusCommands = "e205d492"
)

var statusNames = map[string]string{
	StatusBacklog:    "Backlog",
	StatusDiscussion: "Discussion",
	StatusTasks:      "Tasks",
	StatusReady:      "Ready",
	StatusInProgress: "In progress",
	StatusInReview:   "In review",
	StatusDone:       "Done",
	StatusFailed:     "Failed",
	StatusCommands:   "Commands",
}

// StatusName returns the human-readable label for a Project v2 Status option ID.
func StatusName(id string) string {
	if name, ok := statusNames[id]; ok {
		return name
	}
	return id
}

// GithubAppConfig holds GitHub App authentication settings.
type GithubAppConfig struct {
	AppID          int64
	InstallationID int64
	PrivateKeyPath string
}

// SandboxConfig holds bubblewrap sandbox settings.
type SandboxConfig struct {
	CacheDirs              []string
	RoBinds                []string
	MiseTrustedConfigPaths []string
}

// HeadroomConfig holds settings for the opt-in headroom compression proxy (#628).
// When Enabled is false the daemon starts nothing and behaves identically to a
// build without headroom.
type HeadroomConfig struct {
	Enabled bool
	Port    int
	// Bin is the operator-supplied launch command (program + optional args).
	// symphony only starts and monitors it; it never owns headroom packaging.
	Bin string
	// Mode is "token" or "cache" — recorded for observability and the
	// downstream ANTHROPIC_BASE_URL wiring (#629).
	Mode string
}

// RunnerRetry holds auto-retry policy configuration.
type RunnerRetry struct {
	MaxAttempts  int
	WindowSecs   int
	MaxPerWindow int
}

// RunnerConfig holds heartbeat / timeout thresholds for claude execution.
type RunnerConfig struct {
	ClaudeTimeout                 time.Duration
	IdleTimeout                   time.Duration
	ToolIdleTimeout               time.Duration
	HeartbeatCheckInterval        time.Duration
	RateLimitMaxWait              time.Duration
	RateLimitWarningWindow        time.Duration
	RateLimitWarningThreshold     int
	RateLimitResetBuffer          time.Duration
	CIPushGrace                   time.Duration
	StopMaxAttempts               int
	PatternExploreWindow          int
	PatternExploreMinMatch        int
	ContextCommentLimit           int
	ContextCommentBodyMaxChars    int
	ContextRelatedBodyMaxChars    int
	CompactThresholdTokens        int64
	CompactGrace                  time.Duration
	PoolCompactThresholdTokens    int64
	PoolIdleTimeoutMin            int
	PoolMaxSize                   int
	PoolDrainTimeoutSec           int
	PoolShutdownGraceSec          int
	PoolCircuitBreakerThreshold   int
	PoolCircuitBreakerRecoverySec int
	PoolEnabled                   bool
	PoolMaxProcessAgeMin          int
	PoolRestartOnModeSwitch       bool
	BotCommandBoardIssueNumbers   []int
	BotCommandBoardLabel          string
	Retry                         RunnerRetry
}

// Config holds runtime configuration as a dynamic map.
// All values are stored in the internal raw map; use the typed accessor
// methods (GetString, GetDuration, GetInt, etc.) to read them.
//
// The raw map is the single source of truth — there are no parallel exported
// struct fields. Adding a new TOML key + schema entry is all that is needed
// for it to appear in GET /api/config/schema without any code change here.
type Config struct {
	raw      map[string]any
	devMode  bool
	projects []ProjectConfig // nil = not configured; []ProjectConfig{} = explicitly empty
}

// detectDevMode returns true when running under go test or SYMPHONY_ENV=dev.
func detectDevMode() bool {
	return testing.Testing() || os.Getenv("SYMPHONY_ENV") == "dev"
}

// checkRegistered panics (dev mode) or warns (prod mode) when key is not in
// Schema. Must be called after nil guards and before raw map lookup.
func (c *Config) checkRegistered(key string) {
	if _, ok := Schema[key]; ok {
		return
	}
	if c.devMode {
		panic(fmt.Sprintf("config: %q — key not registered in Schema", key))
	}
	slog.Warn("config: unregistered key referenced", "key", key)
}

// ── typed accessors ──────────────────────────────────────────────────────────

// GetString returns the string value for the given dotted key.
// Returns "" when the key is absent or has a non-string value.
func (c *Config) GetString(key string) string {
	if c == nil || c.raw == nil {
		return ""
	}
	c.checkRegistered(key)
	v, _ := c.raw[key].(string)
	return v
}

// GetDuration returns the time.Duration value for the given dotted key.
// Returns 0 when the key is absent or has a non-Duration value.
func (c *Config) GetDuration(key string) time.Duration {
	if c == nil || c.raw == nil {
		return 0
	}
	c.checkRegistered(key)
	v, _ := c.raw[key].(time.Duration)
	return v
}

// GetInt returns the int value for the given dotted key.
// Returns 0 when the key is absent.
func (c *Config) GetInt(key string) int {
	if c == nil || c.raw == nil {
		return 0
	}
	c.checkRegistered(key)
	switch v := c.raw[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

// GetInt64 returns the int64 value for the given dotted key.
// Returns 0 when the key is absent.
func (c *Config) GetInt64(key string) int64 {
	if c == nil || c.raw == nil {
		return 0
	}
	c.checkRegistered(key)
	switch v := c.raw[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

// GetBool returns the bool value for the given dotted key.
// Returns false when the key is absent.
func (c *Config) GetBool(key string) bool {
	if c == nil || c.raw == nil {
		return false
	}
	c.checkRegistered(key)
	v, _ := c.raw[key].(bool)
	return v
}

// GetStringSlice returns the []string value for the given dotted key.
// Returns nil when the key is absent.
func (c *Config) GetStringSlice(key string) []string {
	if c == nil || c.raw == nil {
		return nil
	}
	c.checkRegistered(key)
	v, _ := c.raw[key].([]string)
	return v
}

// GetIntSlice returns the []int value for the given dotted key.
// Returns nil when the key is absent.
func (c *Config) GetIntSlice(key string) []int {
	if c == nil || c.raw == nil {
		return nil
	}
	c.checkRegistered(key)
	v, _ := c.raw[key].([]int)
	return v
}

// GetStringMap returns the map[string]string value for the given dotted key.
// Returns nil when the key is absent.
func (c *Config) GetStringMap(key string) map[string]string {
	if c == nil || c.raw == nil {
		return nil
	}
	c.checkRegistered(key)
	switch t := c.raw[key].(type) {
	case map[string]string:
		return t
	case map[string]any:
		out := make(map[string]string, len(t))
		for k, v := range t {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	return nil
}

// All returns a shallow copy of the raw map, suitable for the schema endpoint.
func (c *Config) All() map[string]any {
	if c == nil || c.raw == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(c.raw))
	for k, v := range c.raw {
		out[k] = v
	}
	return out
}

// CloneForProject returns a shallow copy of the Config with per-project overrides
// applied from pc. Only non-empty fields in pc override the global value; empty
// fields fall back to the global config (schema default or env var).
// The projects slice is shared (not deep-copied) since it is read-only after construction.
// Used by the multi-project daemon to give each per-project Poller its own
// effective config without modifying the global one.
func (c *Config) CloneForProject(pc ProjectConfig) *Config {
	raw := make(map[string]any, len(c.raw))
	for k, v := range c.raw {
		raw[k] = v
	}
	overrides := []struct {
		key string
		val string
	}{
		{"project_id", pc.ProjectID},
		{"status_field_id", pc.StatusFieldID},
		{"status_backlog_id", pc.StatusBacklogID},
		{"status_discussion_id", pc.StatusDiscussionID},
		{"status_tasks_id", pc.StatusTasksID},
		{"status_ready_id", pc.StatusReadyID},
		{"status_in_progress_id", pc.StatusInProgressID},
		{"status_in_review_id", pc.StatusInReviewID},
		{"status_done_id", pc.StatusDoneID},
		{"status_failed_id", pc.StatusFailedID},
		{"status_command_board_id", pc.StatusCommandBoardID},
	}
	for _, o := range overrides {
		if o.val != "" {
			raw[o.key] = o.val
		}
	}
	return &Config{raw: raw, devMode: c.devMode, projects: c.projects}
}

// Set writes a value into the raw map. Intended for use in tests.
// Production code should use Load to populate the Config.
func (c *Config) Set(key string, value any) {
	if c.raw == nil {
		c.raw = make(map[string]any)
	}
	c.raw[key] = value
}

// ── sub-config builders ──────────────────────────────────────────────────────

// GitHubApp constructs a GithubAppConfig from the map values.
func (c *Config) GitHubApp() GithubAppConfig {
	return GithubAppConfig{
		AppID:          c.GetInt64("github_app.app_id"),
		InstallationID: c.GetInt64("github_app.installation_id"),
		PrivateKeyPath: c.GetString("github_app.private_key_path"),
	}
}

// Sandbox constructs a SandboxConfig from the map values.
func (c *Config) Sandbox() SandboxConfig {
	return SandboxConfig{
		CacheDirs:              c.GetStringSlice("sandbox.cache_dirs"),
		RoBinds:                c.GetStringSlice("sandbox.ro_binds"),
		MiseTrustedConfigPaths: c.GetStringSlice("sandbox.mise_trusted_config_paths"),
	}
}

// Headroom constructs a HeadroomConfig from the map values (#628).
func (c *Config) Headroom() HeadroomConfig {
	return HeadroomConfig{
		Enabled: c.GetBool("headroom.enabled"),
		Port:    c.GetInt("headroom.port"),
		Bin:     c.GetString("headroom.bin"),
		Mode:    c.GetString("headroom.mode"),
	}
}

// WorktreeGCConfig holds settings for the periodic worktree GC scanner (#641).
type WorktreeGCConfig struct {
	Enabled  bool
	Mode     string
	Interval time.Duration
}

// WorktreeGC constructs a WorktreeGCConfig from the map values.
// Unset mode defaults to "dry_run"; unset interval defaults to 6h.
func (c *Config) WorktreeGC() WorktreeGCConfig {
	mode := c.GetString("worktree_gc.mode")
	if mode == "" {
		mode = "dry_run"
	}
	interval := c.GetDuration("worktree_gc.interval")
	if interval == 0 {
		interval = 6 * time.Hour
	}
	return WorktreeGCConfig{
		Enabled:  c.GetBool("worktree_gc.enabled"),
		Mode:     mode,
		Interval: interval,
	}
}

// Runner constructs a RunnerConfig from the map values.
func (c *Config) Runner() RunnerConfig {
	return RunnerConfig{
		ClaudeTimeout:                 c.GetDuration("runner.claude_timeout"),
		IdleTimeout:                   c.GetDuration("runner.idle_timeout"),
		ToolIdleTimeout:               c.GetDuration("runner.tool_idle_timeout"),
		HeartbeatCheckInterval:        c.GetDuration("runner.heartbeat_check_interval"),
		RateLimitMaxWait:              c.GetDuration("runner.rate_limit_max_wait"),
		RateLimitWarningWindow:        c.GetDuration("runner.rate_limit_warning_window"),
		RateLimitWarningThreshold:     c.GetInt("runner.rate_limit_warning_threshold"),
		RateLimitResetBuffer:          c.GetDuration("runner.rate_limit_reset_buffer"),
		CIPushGrace:                   c.GetDuration("runner.ci_push_grace"),
		StopMaxAttempts:               c.GetInt("runner.stop_max_attempts"),
		PatternExploreWindow:          c.GetInt("runner.pattern_explore_window"),
		PatternExploreMinMatch:        c.GetInt("runner.pattern_explore_min_match"),
		ContextCommentLimit:           c.GetInt("runner.context_comment_limit"),
		ContextCommentBodyMaxChars:    c.GetInt("runner.context_comment_body_max_chars"),
		ContextRelatedBodyMaxChars:    c.GetInt("runner.context_related_body_max_chars"),
		CompactThresholdTokens:        c.GetInt64("runner.compact_threshold_tokens"),
		CompactGrace:                  c.GetDuration("runner.compact_grace"),
		PoolCompactThresholdTokens:    c.GetInt64("runner.pool_compact_threshold_tokens"),
		PoolIdleTimeoutMin:            c.GetInt("runner.pool_idle_timeout_min"),
		PoolMaxSize:                   c.GetInt("runner.pool_max_size"),
		PoolDrainTimeoutSec:           c.GetInt("runner.pool_drain_timeout_sec"),
		PoolShutdownGraceSec:          c.GetInt("runner.pool_shutdown_grace_sec"),
		PoolCircuitBreakerThreshold:   c.GetInt("runner.pool_circuit_breaker_threshold"),
		PoolCircuitBreakerRecoverySec: c.GetInt("runner.pool_circuit_breaker_recovery_sec"),
		PoolEnabled:                   c.GetBool("runner.pool_enabled"),
		PoolMaxProcessAgeMin:          c.GetInt("runner.pool_max_process_age_min"),
		PoolRestartOnModeSwitch:       c.GetBool("runner.pool_restart_on_mode_switch"),
		BotCommandBoardIssueNumbers:   c.GetIntSlice("runner.command_board_issue_numbers"),
		BotCommandBoardLabel:          c.GetString("runner.command_board_label"),
		Retry: RunnerRetry{
			MaxAttempts:  c.GetInt("runner.retry.max_attempts"),
			WindowSecs:   c.GetInt("runner.retry.window_secs"),
			MaxPerWindow: c.GetInt("runner.retry.max_per_window"),
		},
	}
}

// ── special methods ──────────────────────────────────────────────────────────

// BotModelAliases returns the sorted set of model-alias keys in bot.models.
func (c *Config) BotModelAliases() []string {
	m := c.GetStringMap("bot.models")
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ResolveWorkspaceDir returns the configured workspace dir or ~/Workspace.
func (c *Config) ResolveWorkspaceDir(home string) string {
	if d := c.GetString("workspace.dir"); d != "" {
		return d
	}
	return filepath.Join(home, "Workspace")
}

// StartCommentToken returns the GitHub token used to post the "Symphony 起動"
// start comment (#471). When bot.bot_token is set, the comment is posted by the
// bot account (symphony-bot-rengotaku); otherwise it falls back to
// gh_classic_token so deployments without a bot PAT continue to work.
func (c *Config) StartCommentToken() string {
	if t := c.GetString("bot.bot_token"); t != "" {
		return t
	}
	return c.GetString("gh_classic_token")
}

// DefaultBotModels returns the built-in alias → model ID map.
func DefaultBotModels() map[string]string {
	return map[string]string{
		"opus":   "claude-opus-4-7",
		"sonnet": "claude-sonnet-4-6",
	}
}

// ── loader ───────────────────────────────────────────────────────────────────

// Load reads configuration from schema defaults → TOML file → env vars.
// Env vars take the highest precedence. Returns an error if required fields
// are absent after loading.
func Load(ctx context.Context) (*Config, error) {
	c, err := loadCore(ctx)
	if err != nil {
		return nil, err
	}
	// Step 5: validate required fields.
	for key, meta := range Schema {
		if !meta.Required {
			continue
		}
		if c.GetString(key) == "" {
			return nil, fmt.Errorf("missing required config: set env var %s", meta.EnvVar)
		}
	}
	return c, nil
}

// LoadRaw reads configuration from schema defaults → TOML file → env vars,
// skipping required-field validation. Use for GET /api/config to display the
// effective config in the UI even when required env vars are absent.
func LoadRaw(ctx context.Context) (*Config, error) {
	return loadCore(ctx)
}

// loadCore implements steps 1–4 of the loading pipeline: defaults, TOML,
// env vars, bot.models merge. Does not validate required fields.
func loadCore(_ context.Context) (*Config, error) {
	c := &Config{raw: make(map[string]any), devMode: detectDevMode()}

	// Step 1: apply schema defaults.
	for key, meta := range Schema {
		if meta.Default != nil {
			c.raw[key] = cloneDefault(meta.Default)
		}
	}

	// Step 2: load TOML file (overrides defaults; env wins later).
	// bot.models is handled in step 4 with a special per-key merge — skip it here.
	// projects: [] is extracted before flattening and stored in c.projects.
	var tomlModelsRaw map[string]any
	if tomlMap, ok := loadTomlMap(); ok {
		// Step 2a: extract projects before flattening (new [[projects]] form and legacy
		// top-level project_url / board_issue_url).
		projects, err := extractProjectsFromToml(tomlMap)
		if err != nil {
			return nil, err
		}
		c.projects = projects

		flat := flattenTomlMap(tomlMap, "")
		for key, val := range flat {
			if key == "bot.models" {
				// Captured for step 4 merge; do not overwrite the default here.
				if m, ok := val.(map[string]any); ok {
					tomlModelsRaw = m
				}
				continue
			}
			// Skip project-related keys that were extracted in step 2a.
			if key == "projects" || key == "project_url" || key == "board_issue_url" {
				continue
			}
			// Only apply TOML values for keys without an env override.
			meta, known := Schema[key]
			if known && meta.EnvVar != "" && os.Getenv(meta.EnvVar) != "" {
				continue
			}
			if known {
				parsed, err := coerceTomlValue(val, meta.Type)
				if err != nil {
					// Silently ignore invalid TOML values; env/default wins.
					continue
				}
				c.raw[key] = parsed
			} else {
				// Unknown key: preserve as-is (dynamic extension support).
				c.raw[key] = val
			}
		}
	}

	// Step 3: load env vars (highest precedence for known fields).
	for key, meta := range Schema {
		if meta.EnvVar == "" {
			continue
		}
		val := os.Getenv(meta.EnvVar)
		if val == "" {
			continue
		}
		parsed, err := parseEnvValue(val, meta.Type)
		if err != nil {
			return nil, fmt.Errorf("config: parse env %s (%q): %w", meta.EnvVar, val, err)
		}
		c.raw[key] = parsed
	}

	// Step 4: merge TOML [bot.models] overrides per-key on top of the defaults.
	// Starting from DefaultBotModels ensures the built-in aliases survive when
	// the operator only overrides one of them (e.g. bumping opus without re-listing sonnet).
	models := DefaultBotModels()
	for k, v := range tomlModelsRaw {
		if s, ok := v.(string); ok {
			if s == "" {
				delete(models, k)
			} else {
				models[k] = s
			}
		}
	}
	c.raw["bot.models"] = models

	return c, nil
}

// LoadWorkspaceDir resolves the workspace dir without loading the full Config.
// Resolution order: env → TOML → ~/Workspace.
func LoadWorkspaceDir(home string) string {
	if w := os.Getenv("SYMPHONY_WORKSPACE_DIR"); w != "" {
		return w
	}
	if tomlMap, ok := loadTomlMap(); ok {
		if ws, ok := tomlMap["workspace"].(map[string]any); ok {
			if dir, ok := ws["dir"].(string); ok && dir != "" {
				return dir
			}
		}
	}
	return filepath.Join(home, "Workspace")
}

// ── internal helpers ─────────────────────────────────────────────────────────

// loadTomlMap parses ~/.config/symphony/config.toml into a raw nested map.
func loadTomlMap() (map[string]any, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false
	}
	path := filepath.Join(home, ".config", "symphony", "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if err := toml.Unmarshal(data, &m); err != nil {
		return nil, false
	}
	return m, true
}

// flattenTomlMap converts a nested TOML map to a flat map with dotted keys.
// Values whose dotted key appears in Schema as a non-section type are kept
// as-is (e.g. bot.models remains a map[string]any, not flattened further).
func flattenTomlMap(m map[string]any, prefix string) map[string]any {
	result := make(map[string]any)
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		nested, isMap := v.(map[string]any)
		meta, inSchema := Schema[key]
		switch {
		case inSchema && meta.Type == FieldTypeStringMap:
			// Leaf map type — keep the whole value (don't recurse).
			result[key] = v
		case isMap && !inSchema:
			// Unknown section — recurse to flatten.
			for fk, fv := range flattenTomlMap(nested, key) {
				result[fk] = fv
			}
		case isMap && inSchema:
			// Schema entry exists but its type is not StringMap — still recurse
			// because the schema key might be a section container (shouldn't
			// happen in practice, but be defensive).
			for fk, fv := range flattenTomlMap(nested, key) {
				result[fk] = fv
			}
		default:
			result[key] = v
		}
	}
	return result
}

// coerceTomlValue converts a raw TOML value (any) to the Go type specified
// by FieldType. TOML numbers arrive as int64 or float64 depending on the
// spec, booleans as bool, strings as string, arrays as []any.
func coerceTomlValue(v any, ft FieldType) (any, error) {
	switch ft {
	case FieldTypeString:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("expected string, got %T", v)
	case FieldTypeBool:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("expected bool, got %T", v)
	case FieldTypeInt:
		switch n := v.(type) {
		case int64:
			return int(n), nil
		case int:
			return n, nil
		case float64:
			return int(n), nil
		}
		return nil, fmt.Errorf("expected int, got %T", v)
	case FieldTypeInt64:
		switch n := v.(type) {
		case int64:
			return n, nil
		case int:
			return int64(n), nil
		case float64:
			return int64(n), nil
		}
		return nil, fmt.Errorf("expected int64, got %T", v)
	case FieldTypeDuration:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expected duration string, got %T", v)
		}
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid duration %q", s)
		}
		return d, nil
	case FieldTypeStringSlice:
		if arr, ok := v.([]any); ok {
			out := make([]string, 0, len(arr))
			for _, item := range arr {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("[]string element is %T", item)
				}
				out = append(out, s)
			}
			return out, nil
		}
		if ss, ok := v.([]string); ok {
			return ss, nil
		}
		return nil, fmt.Errorf("expected []string, got %T", v)
	case FieldTypeIntSlice:
		if arr, ok := v.([]any); ok {
			out := make([]int, 0, len(arr))
			for _, item := range arr {
				switch n := item.(type) {
				case int64:
					out = append(out, int(n))
				case int:
					out = append(out, n)
				case float64:
					out = append(out, int(n))
				default:
					return nil, fmt.Errorf("[]int element is %T", item)
				}
			}
			return out, nil
		}
		return nil, fmt.Errorf("expected []int, got %T", v)
	case FieldTypeStringMap:
		if m, ok := v.(map[string]any); ok {
			out := make(map[string]string, len(m))
			for k, val := range m {
				if s, ok := val.(string); ok {
					out[k] = s
				}
			}
			return out, nil
		}
		if m, ok := v.(map[string]string); ok {
			return m, nil
		}
		return nil, fmt.Errorf("expected map[string]string, got %T", v)
	}
	return nil, fmt.Errorf("unknown field type %q", ft)
}

// parseEnvValue parses a raw env-var string into the Go type for FieldType.
func parseEnvValue(val string, ft FieldType) (any, error) {
	switch ft {
	case FieldTypeString:
		return val, nil
	case FieldTypeBool:
		b, err := strconv.ParseBool(val)
		if err != nil {
			return nil, err
		}
		return b, nil
	case FieldTypeInt:
		n, err := strconv.Atoi(val)
		if err != nil {
			return nil, err
		}
		return n, nil
	case FieldTypeInt64:
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return nil, err
		}
		return n, nil
	case FieldTypeDuration:
		d, err := time.ParseDuration(val)
		if err != nil {
			return nil, err
		}
		return d, nil
	case FieldTypeStringSlice:
		if val == "" {
			return []string{}, nil
		}
		return strings.Split(val, ","), nil
	case FieldTypeIntSlice:
		if val == "" {
			return []int{}, nil
		}
		parts := strings.Split(val, ",")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		}
		return out, nil
	case FieldTypeStringMap:
		// No CSV format for maps — env not supported.
		return nil, fmt.Errorf("env override not supported for StringMap fields")
	}
	return nil, fmt.Errorf("unknown field type %q", ft)
}

// cloneDefault returns a deep-enough copy of a default value so that callers
// cannot accidentally mutate the schema's default via a shared reference.
func cloneDefault(v any) any {
	switch t := v.(type) {
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, v := range t {
			out[k] = v
		}
		return out
	case []string:
		out := make([]string, len(t))
		copy(out, t)
		return out
	case []int:
		out := make([]int, len(t))
		copy(out, t)
		return out
	default:
		return v
	}
}
