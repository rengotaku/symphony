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
