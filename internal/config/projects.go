package config

import (
	"fmt"
	"strings"
)

// ProjectConfig holds per-project settings for a single GitHub Projects v2 project.
type ProjectConfig struct {
	ProjectURL    string   // project_url (required when using projects:[] form)
	BoardIssueURL string   // board_issue_url (optional)
	Repos         []string // repos (optional allowlist)
	// ProjectID is the GitHub Projects v2 node ID (e.g. "PVT_kwHOADGAFs4BWfYu").
	// Optional: when empty the daemon falls back to the global project_id config key.
	ProjectID string // project_id (optional per-project override)
	// StatusFieldID is the Status field node ID for the project.
	// Optional: when empty the daemon falls back to the global status_field_id config key.
	StatusFieldID string // status_field_id (optional per-project override)

	// Per-project Status option ID overrides. All are optional; when empty the
	// global config value (schema default or env var) is used as the fallback.
	StatusBacklogID      string // status_backlog_id
	StatusDiscussionID   string // status_discussion_id
	StatusTasksID        string // status_tasks_id
	StatusReadyID        string // status_ready_id
	StatusInProgressID   string // status_in_progress_id
	StatusInReviewID     string // status_in_review_id
	StatusDoneID         string // status_done_id
	StatusFailedID       string // status_failed_id
	StatusCommandBoardID string // status_command_board_id
}

// Projects returns the list of project configurations parsed from the TOML file.
// Returns nil when no projects: section and no legacy top-level keys are present
// (i.e., the operator has not yet configured the multi-project feature).
func (c *Config) Projects() []ProjectConfig {
	return c.projects
}

// extractProjectsFromToml reads project configuration from the raw TOML map.
//
// Supported forms:
//   - New form:    [[projects]] entries (auto-wraps into []ProjectConfig)
//   - Legacy form: top-level project_url / board_issue_url (auto-adapted into a
//     single-element slice for backward compatibility)
//
// Returns an error when both forms are present simultaneously (ambiguous config).
// Returns nil when neither form is present (backward-compat: existing configs work).
func extractProjectsFromToml(tomlMap map[string]any) ([]ProjectConfig, error) {
	_, hasProjects := tomlMap["projects"]
	_, hasLegacyURL := tomlMap["project_url"]
	_, hasLegacyBoardURL := tomlMap["board_issue_url"]
	hasLegacy := hasLegacyURL || hasLegacyBoardURL

	if hasProjects && hasLegacy {
		return nil, fmt.Errorf("config: ambiguous: both `projects:` and legacy top-level project keys (project_url/board_issue_url) are set; remove one form")
	}

	if hasProjects {
		return parseProjectsFromRaw(tomlMap["projects"])
	}

	if hasLegacy {
		return []ProjectConfig{adaptLegacyProject(tomlMap)}, nil
	}

	return nil, nil
}

// parseProjectsFromRaw converts the raw TOML value for the projects key into []ProjectConfig.
// The BurntSushi TOML library returns [[section]] arrays as []map[string]any, while
// hand-constructed test maps use []any — both are handled here.
func parseProjectsFromRaw(raw any) ([]ProjectConfig, error) {
	var entries []map[string]any

	switch v := raw.(type) {
	case []map[string]any:
		entries = v
	case []any:
		entries = make([]map[string]any, 0, len(v))
		for i, item := range v {
			entry, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("projects[%d]: expected table, got %T", i, item)
			}
			entries = append(entries, entry)
		}
	default:
		return nil, fmt.Errorf("projects must be an array of tables, got %T", raw)
	}

	out := make([]ProjectConfig, 0, len(entries))
	for i, entry := range entries {
		pc, err := parseProjectEntry(entry)
		if err != nil {
			return nil, fmt.Errorf("projects[%d]: %w", i, err)
		}
		out = append(out, pc)
	}
	return out, nil
}

// parseProjectEntry parses one project entry from a raw TOML table.
func parseProjectEntry(raw map[string]any) (ProjectConfig, error) {
	pc := ProjectConfig{}

	if v, ok := raw["project_url"]; ok {
		s, ok := v.(string)
		if !ok {
			return ProjectConfig{}, fmt.Errorf("project_url must be a string, got %T", v)
		}
		pc.ProjectURL = s
	}

	if v, ok := raw["board_issue_url"]; ok {
		s, ok := v.(string)
		if !ok {
			return ProjectConfig{}, fmt.Errorf("board_issue_url must be a string, got %T", v)
		}
		pc.BoardIssueURL = s
	}

	if v, ok := raw["project_id"]; ok {
		s, ok := v.(string)
		if !ok {
			return ProjectConfig{}, fmt.Errorf("project_id must be a string, got %T", v)
		}
		pc.ProjectID = s
	}

	if v, ok := raw["status_field_id"]; ok {
		s, ok := v.(string)
		if !ok {
			return ProjectConfig{}, fmt.Errorf("status_field_id must be a string, got %T", v)
		}
		pc.StatusFieldID = s
	}

	if v, ok := raw["repos"]; ok {
		arr, ok := v.([]any)
		if !ok {
			return ProjectConfig{}, fmt.Errorf("repos must be an array of strings, got %T", v)
		}
		repos := make([]string, 0, len(arr))
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				return ProjectConfig{}, fmt.Errorf("repos: element must be a string, got %T", item)
			}
			repos = append(repos, s)
		}
		pc.Repos = repos
	}

	statusOptionFields := []struct {
		key  string
		dest *string
	}{
		{"status_backlog_id", &pc.StatusBacklogID},
		{"status_discussion_id", &pc.StatusDiscussionID},
		{"status_tasks_id", &pc.StatusTasksID},
		{"status_ready_id", &pc.StatusReadyID},
		{"status_in_progress_id", &pc.StatusInProgressID},
		{"status_in_review_id", &pc.StatusInReviewID},
		{"status_done_id", &pc.StatusDoneID},
		{"status_failed_id", &pc.StatusFailedID},
		{"status_command_board_id", &pc.StatusCommandBoardID},
	}
	for _, f := range statusOptionFields {
		if v, ok := raw[f.key]; ok {
			s, ok := v.(string)
			if !ok {
				return ProjectConfig{}, fmt.Errorf("%s must be a string, got %T", f.key, v)
			}
			*f.dest = s
		}
	}

	return pc, nil
}

// adaptLegacyProject reads old-style top-level project_url / board_issue_url keys
// and wraps them into a single ProjectConfig for backward compatibility.
func adaptLegacyProject(tomlMap map[string]any) ProjectConfig {
	pc := ProjectConfig{}
	if v, ok := tomlMap["project_url"]; ok {
		if s, ok := v.(string); ok {
			pc.ProjectURL = s
		}
	}
	if v, ok := tomlMap["board_issue_url"]; ok {
		if s, ok := v.(string); ok {
			pc.BoardIssueURL = s
		}
	}
	return pc
}

// ProjectsToRaw converts a slice of ProjectConfig to a []map[string]any suitable
// for TOML array-of-tables encoding ([[projects]]) and JSON serialization.
// A nil input is treated as an empty slice (returns empty non-nil slice).
func ProjectsToRaw(projects []ProjectConfig) []map[string]any {
	out := make([]map[string]any, 0, len(projects))
	for i := range projects {
		p := &projects[i]
		entry := map[string]any{
			"project_url": p.ProjectURL,
		}
		if p.BoardIssueURL != "" {
			entry["board_issue_url"] = p.BoardIssueURL
		}
		if len(p.Repos) > 0 {
			entry["repos"] = p.Repos
		}
		if p.ProjectID != "" {
			entry["project_id"] = p.ProjectID
		}
		if p.StatusFieldID != "" {
			entry["status_field_id"] = p.StatusFieldID
		}
		optionFields := []struct {
			key string
			val string
		}{
			{"status_backlog_id", p.StatusBacklogID},
			{"status_discussion_id", p.StatusDiscussionID},
			{"status_tasks_id", p.StatusTasksID},
			{"status_ready_id", p.StatusReadyID},
			{"status_in_progress_id", p.StatusInProgressID},
			{"status_in_review_id", p.StatusInReviewID},
			{"status_done_id", p.StatusDoneID},
			{"status_failed_id", p.StatusFailedID},
			{"status_command_board_id", p.StatusCommandBoardID},
		}
		for _, f := range optionFields {
			if f.val != "" {
				entry[f.key] = f.val
			}
		}
		out = append(out, entry)
	}
	return out
}

// ValidateProjects checks that the projects list is non-empty and that every entry
// has a project_url. All problems are collected and returned together.
//
// When projects is nil (no projects: section and no legacy keys in the config),
// ValidateProjects is a no-op — single-project deployments that have not yet
// migrated to the new format are not affected.
func ValidateProjects(projects []ProjectConfig) error {
	if projects == nil {
		return nil
	}
	if len(projects) == 0 {
		return fmt.Errorf("projects list is empty: at least one [[projects]] entry is required")
	}

	var errs []string
	for i := range projects {
		if strings.TrimSpace(projects[i].ProjectURL) == "" {
			errs = append(errs, fmt.Sprintf("projects[%d]: project_url is required", i))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("projects validation failed:\n  - %s", strings.Join(errs, "\n  - "))
}
