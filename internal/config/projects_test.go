package config

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── extractProjectsFromToml unit tests ──────────────────────────────────────

func TestExtractProjectsFromToml_Nil_WhenNoKeys(t *testing.T) {
	tomlMap := map[string]any{
		"poller": map[string]any{"interval": "30s"},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	assert.Nil(t, projects, "no project keys → nil (not yet migrated)")
}

func TestExtractProjectsFromToml_NewForm_Single(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url":     "https://github.com/orgs/rengotaku/projects/1",
				"board_issue_url": "https://github.com/rengotaku/symphony/issues/1",
			},
		},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/1", projects[0].BoardIssueURL)
}

func TestExtractProjectsFromToml_NewForm_Multiple(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url":     "https://github.com/orgs/rengotaku/projects/1",
				"board_issue_url": "https://github.com/rengotaku/symphony/issues/1",
			},
			map[string]any{
				"project_url":     "https://github.com/orgs/rengotaku/projects/2",
				"board_issue_url": "https://github.com/rengotaku/symphony/issues/2",
			},
		},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 2)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/2", projects[1].ProjectURL)
}

func TestExtractProjectsFromToml_NewForm_WithRepos(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url": "https://github.com/orgs/rengotaku/projects/1",
				"repos":       []any{"rengotaku/symphony", "rengotaku/other"},
			},
		},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, []string{"rengotaku/symphony", "rengotaku/other"}, projects[0].Repos)
}

func TestExtractProjectsFromToml_NewForm_EmptyArray(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	assert.NotNil(t, projects, "empty array is non-nil — distinct from 'not configured'")
	assert.Len(t, projects, 0)
}

func TestExtractProjectsFromToml_LegacyForm_BothKeys(t *testing.T) {
	tomlMap := map[string]any{
		"project_url":     "https://github.com/orgs/rengotaku/projects/1",
		"board_issue_url": "https://github.com/rengotaku/symphony/issues/1",
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/1", projects[0].BoardIssueURL)
}

func TestExtractProjectsFromToml_LegacyForm_ProjectURLOnly(t *testing.T) {
	tomlMap := map[string]any{
		"project_url": "https://github.com/orgs/rengotaku/projects/1",
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Empty(t, projects[0].BoardIssueURL)
}

func TestExtractProjectsFromToml_LegacyForm_BoardIssueURLOnly(t *testing.T) {
	tomlMap := map[string]any{
		"board_issue_url": "https://github.com/rengotaku/symphony/issues/1",
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Empty(t, projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/1", projects[0].BoardIssueURL)
}

func TestExtractProjectsFromToml_AmbiguousForm_Error(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{"project_url": "https://github.com/orgs/rengotaku/projects/1"},
		},
		"project_url": "https://github.com/orgs/rengotaku/projects/2",
	}
	_, err := extractProjectsFromToml(tomlMap)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous")
}

func TestExtractProjectsFromToml_AmbiguousForm_BoardIssueURLAlone_Error(t *testing.T) {
	tomlMap := map[string]any{
		"projects":        []any{map[string]any{"project_url": "https://..."}},
		"board_issue_url": "https://github.com/rengotaku/symphony/issues/99",
	}
	_, err := extractProjectsFromToml(tomlMap)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous")
}

// ── ValidateProjects unit tests ──────────────────────────────────────────────

func TestValidateProjects_Nil_NoError(t *testing.T) {
	require.NoError(t, ValidateProjects(nil), "nil means 'not configured yet' — must be a no-op")
}

func TestValidateProjects_Valid_NoError(t *testing.T) {
	projects := []ProjectConfig{
		{ProjectURL: "https://github.com/orgs/rengotaku/projects/1"},
		{ProjectURL: "https://github.com/orgs/rengotaku/projects/2"},
	}
	require.NoError(t, ValidateProjects(projects))
}

func TestValidateProjects_EmptySlice_Error(t *testing.T) {
	err := ValidateProjects([]ProjectConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

func TestValidateProjects_MissingProjectURL_Error(t *testing.T) {
	projects := []ProjectConfig{
		{ProjectURL: "https://github.com/orgs/rengotaku/projects/1"},
		{BoardIssueURL: "https://github.com/rengotaku/symphony/issues/99"}, // missing project_url
	}
	err := ValidateProjects(projects)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "projects[1]")
	assert.Contains(t, err.Error(), "project_url")
}

func TestValidateProjects_AllMissingProjectURL_ReportsAll(t *testing.T) {
	projects := []ProjectConfig{
		{BoardIssueURL: "https://..."},
		{BoardIssueURL: "https://..."},
	}
	err := ValidateProjects(projects)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "projects[0]")
	assert.Contains(t, err.Error(), "projects[1]")
}

// ── Load-level integration tests ─────────────────────────────────────────────

func TestLoad_Projects_ExistingConfigUnchanged(t *testing.T) {
	// Existing configs without any project keys must load without error,
	// and Projects() must return nil (backward compatibility proof).
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[poller]
interval = "30s"

[runner]
claude_timeout = "45m"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err, "existing config without projects: must load without error")
	assert.Nil(t, cfg.Projects(), "Projects() must be nil when no projects: section exists")
}

func TestLoad_Projects_NoConfigFile(t *testing.T) {
	// Even with no config file at all, Load succeeds and Projects() is nil.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Nil(t, cfg.Projects())
}

func TestLoad_Projects_NewForm_Single(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/1"
board_issue_url = "https://github.com/rengotaku/symphony/issues/1"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	projects := cfg.Projects()
	require.Len(t, projects, 1)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/1", projects[0].BoardIssueURL)
}

func TestLoad_Projects_NewForm_Multiple(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/1"
board_issue_url = "https://github.com/rengotaku/symphony/issues/1"
repos = ["rengotaku/symphony"]

[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/2"
board_issue_url = "https://github.com/rengotaku/symphony/issues/2"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	projects := cfg.Projects()
	require.Len(t, projects, 2)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, []string{"rengotaku/symphony"}, projects[0].Repos)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/2", projects[1].ProjectURL)
	assert.Nil(t, projects[1].Repos)
}

func TestLoad_Projects_LegacyForm(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
project_url = "https://github.com/orgs/rengotaku/projects/1"
board_issue_url = "https://github.com/rengotaku/symphony/issues/1"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err, "legacy top-level project keys must be auto-adapted without error")
	projects := cfg.Projects()
	require.Len(t, projects, 1, "legacy form wraps into a single-element projects list")
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", projects[0].ProjectURL)
	assert.Equal(t, "https://github.com/rengotaku/symphony/issues/1", projects[0].BoardIssueURL)
}

func TestLoad_Projects_AmbiguousForm_Error(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
project_url = "https://github.com/orgs/rengotaku/projects/1"

[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/2"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	_, err := Load(context.Background())

	require.Error(t, err, "ambiguous config (both projects: and legacy keys) must be rejected")
	assert.Contains(t, err.Error(), "ambiguous")
}

// ── per-project status option ID tests ──────────────────────────────────────

func TestExtractProjectsFromToml_PerProjectStatusOptionIDs(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url":             "https://github.com/orgs/rengotaku/projects/1",
				"status_backlog_id":       "backlog-proj1",
				"status_discussion_id":    "discussion-proj1",
				"status_tasks_id":         "tasks-proj1",
				"status_ready_id":         "ready-proj1",
				"status_in_progress_id":   "inprogress-proj1",
				"status_in_review_id":     "inreview-proj1",
				"status_done_id":          "done-proj1",
				"status_failed_id":        "failed-proj1",
				"status_command_board_id": "commandboard-proj1",
			},
		},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	p := projects[0]
	assert.Equal(t, "backlog-proj1", p.StatusBacklogID)
	assert.Equal(t, "discussion-proj1", p.StatusDiscussionID)
	assert.Equal(t, "tasks-proj1", p.StatusTasksID)
	assert.Equal(t, "ready-proj1", p.StatusReadyID)
	assert.Equal(t, "inprogress-proj1", p.StatusInProgressID)
	assert.Equal(t, "inreview-proj1", p.StatusInReviewID)
	assert.Equal(t, "done-proj1", p.StatusDoneID)
	assert.Equal(t, "failed-proj1", p.StatusFailedID)
	assert.Equal(t, "commandboard-proj1", p.StatusCommandBoardID)
}

func TestExtractProjectsFromToml_PerProjectStatusOptionIDs_PartialOverride(t *testing.T) {
	tomlMap := map[string]any{
		"projects": []any{
			map[string]any{
				"project_url":       "https://github.com/orgs/rengotaku/projects/1",
				"status_backlog_id": "custom-backlog",
			},
		},
	}
	projects, err := extractProjectsFromToml(tomlMap)
	require.NoError(t, err)
	require.Len(t, projects, 1)
	p := projects[0]
	assert.Equal(t, "custom-backlog", p.StatusBacklogID, "explicitly set field must be read")
	assert.Empty(t, p.StatusDiscussionID, "unset field must be empty (falls back to global)")
	assert.Empty(t, p.StatusInProgressID, "unset field must be empty")
}

func TestProjectsToRaw_IncludesStatusOptionIDs(t *testing.T) {
	projects := []ProjectConfig{
		{
			ProjectURL:           "https://github.com/orgs/rengotaku/projects/1",
			StatusBacklogID:      "backlog-x",
			StatusInProgressID:   "inprogress-x",
			StatusInReviewID:     "inreview-x",
			StatusDoneID:         "done-x",
			StatusFailedID:       "failed-x",
			StatusCommandBoardID: "commandboard-x",
		},
	}
	raw := ProjectsToRaw(projects)
	require.Len(t, raw, 1)
	assert.Equal(t, "backlog-x", raw[0]["status_backlog_id"])
	assert.Equal(t, "inprogress-x", raw[0]["status_in_progress_id"])
	assert.Equal(t, "inreview-x", raw[0]["status_in_review_id"])
	assert.Equal(t, "done-x", raw[0]["status_done_id"])
	assert.Equal(t, "failed-x", raw[0]["status_failed_id"])
	assert.Equal(t, "commandboard-x", raw[0]["status_command_board_id"])
	assert.NotContains(t, raw[0], "status_discussion_id", "empty field must not be serialized")
}

func TestProjectsToRaw_EmptyStatusOptionIDsOmitted(t *testing.T) {
	projects := []ProjectConfig{
		{ProjectURL: "https://github.com/orgs/rengotaku/projects/1"},
	}
	raw := ProjectsToRaw(projects)
	require.Len(t, raw, 1)
	for _, key := range []string{
		"status_backlog_id", "status_discussion_id", "status_tasks_id",
		"status_ready_id", "status_in_progress_id", "status_in_review_id",
		"status_done_id", "status_failed_id", "status_command_board_id",
	} {
		assert.NotContains(t, raw[0], key, "empty status option ID must not appear in serialized output")
	}
}

// ── CloneForProject tests ─────────────────────────────────────────────────────

func TestCloneForProject_OverridesAllStatusOptionIDs(t *testing.T) {
	global := &Config{}
	global.Set("project_id", "global-proj")
	global.Set("status_field_id", "global-field")
	global.Set("status_backlog_id", "global-backlog")
	global.Set("status_in_review_id", "global-inreview")
	global.Set("status_failed_id", "global-failed")
	global.Set("status_in_progress_id", "global-inprogress")
	global.Set("status_done_id", "global-done")

	pc := ProjectConfig{
		ProjectID:            "proj-b",
		StatusFieldID:        "field-b",
		StatusBacklogID:      "backlog-b",
		StatusDiscussionID:   "discussion-b",
		StatusTasksID:        "tasks-b",
		StatusReadyID:        "ready-b",
		StatusInProgressID:   "inprogress-b",
		StatusInReviewID:     "inreview-b",
		StatusDoneID:         "done-b",
		StatusFailedID:       "failed-b",
		StatusCommandBoardID: "commandboard-b",
	}
	cloned := global.CloneForProject(pc)

	assert.Equal(t, "proj-b", cloned.GetString("project_id"))
	assert.Equal(t, "field-b", cloned.GetString("status_field_id"))
	assert.Equal(t, "backlog-b", cloned.GetString("status_backlog_id"))
	assert.Equal(t, "discussion-b", cloned.GetString("status_discussion_id"))
	assert.Equal(t, "tasks-b", cloned.GetString("status_tasks_id"))
	assert.Equal(t, "ready-b", cloned.GetString("status_ready_id"))
	assert.Equal(t, "inprogress-b", cloned.GetString("status_in_progress_id"))
	assert.Equal(t, "inreview-b", cloned.GetString("status_in_review_id"))
	assert.Equal(t, "done-b", cloned.GetString("status_done_id"))
	assert.Equal(t, "failed-b", cloned.GetString("status_failed_id"))
	assert.Equal(t, "commandboard-b", cloned.GetString("status_command_board_id"))
}

func TestCloneForProject_EmptyFieldsFallbackToGlobal(t *testing.T) {
	global := &Config{}
	global.Set("project_id", "global-proj")
	global.Set("status_backlog_id", "global-backlog")
	global.Set("status_in_review_id", "global-inreview")
	global.Set("status_failed_id", "global-failed")

	cloned := global.CloneForProject(ProjectConfig{})

	assert.Equal(t, "global-proj", cloned.GetString("project_id"), "empty ProjectID keeps global value")
	assert.Equal(t, "global-backlog", cloned.GetString("status_backlog_id"), "empty StatusBacklogID keeps global value")
	assert.Equal(t, "global-inreview", cloned.GetString("status_in_review_id"), "empty StatusInReviewID keeps global value")
	assert.Equal(t, "global-failed", cloned.GetString("status_failed_id"), "empty StatusFailedID keeps global value")
}

func TestCloneForProject_DoesNotMutateGlobal(t *testing.T) {
	global := &Config{}
	global.Set("project_id", "global-proj")
	global.Set("status_backlog_id", "global-backlog")

	_ = global.CloneForProject(ProjectConfig{
		ProjectID:       "proj-b",
		StatusBacklogID: "backlog-b",
	})

	assert.Equal(t, "global-proj", global.GetString("project_id"), "CloneForProject must not mutate the original config")
	assert.Equal(t, "global-backlog", global.GetString("status_backlog_id"), "CloneForProject must not mutate the original config")
}

// ── Load-level integration tests for per-project status IDs ─────────────────

func TestLoad_Projects_PerProjectStatusOptionIDs(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/1"
status_backlog_id = "backlog-proj1"
status_in_review_id = "inreview-proj1"

[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/2"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	projects := cfg.Projects()
	require.Len(t, projects, 2)
	assert.Equal(t, "backlog-proj1", projects[0].StatusBacklogID)
	assert.Equal(t, "inreview-proj1", projects[0].StatusInReviewID)
	assert.Empty(t, projects[1].StatusBacklogID, "project 2 has no override; empty = uses global fallback")

	// Verify CloneForProject propagates the per-project status IDs into the config.
	cloned := cfg.CloneForProject(projects[0])
	assert.Equal(t, "backlog-proj1", cloned.GetString("status_backlog_id"))
	assert.Equal(t, "inreview-proj1", cloned.GetString("status_in_review_id"))

	// project 2: no override → global schema default survives.
	cloned2 := cfg.CloneForProject(projects[1])
	assert.Equal(t, cfg.GetString("status_backlog_id"), cloned2.GetString("status_backlog_id"),
		"project with no override uses global value")
}

// Regression test: single-project (legacy) config continues to work unchanged.
func TestLoad_Projects_LegacyForm_StatusOptionIDsUseGlobalDefaults(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
project_url = "https://github.com/orgs/rengotaku/projects/1"
board_issue_url = "https://github.com/rengotaku/symphony/issues/1"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	projects := cfg.Projects()
	require.Len(t, projects, 1)
	// Legacy form does not set per-project status option IDs.
	assert.Empty(t, projects[0].StatusBacklogID)
	assert.Empty(t, projects[0].StatusInReviewID)
	assert.Empty(t, projects[0].StatusFailedID)
	// Global schema defaults must be reachable via config.
	assert.Equal(t, "132beccd", cfg.GetString("status_backlog_id"), "schema default for status_backlog_id")
	assert.Equal(t, "5f7caced", cfg.GetString("status_in_review_id"), "schema default for status_in_review_id")
	assert.Equal(t, "4d0d86c3", cfg.GetString("status_failed_id"), "schema default for status_failed_id")
}

func TestLoad_Projects_GlobalKeysUnaffected(t *testing.T) {
	// Global keys (throttle, model, workspace, symphony.max_concurrent_runs)
	// must remain at the top level and not be moved into projects[].
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[symphony]
max_concurrent_runs = 5

[[projects]]
project_url = "https://github.com/orgs/rengotaku/projects/1"
board_issue_url = "https://github.com/rengotaku/symphony/issues/1"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 5, cfg.GetInt("symphony.max_concurrent_runs"), "global key must still be loaded")
	require.Len(t, cfg.Projects(), 1)
	assert.Equal(t, "https://github.com/orgs/rengotaku/projects/1", cfg.Projects()[0].ProjectURL)
}
