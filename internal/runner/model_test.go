package runner

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"symphony/internal/config"
)

// TestResolveModel covers the alias → full model ID resolution path for #55.
// Empty alias falls back to "sonnet" so the pre-#55 default holds. A
// configured alias wins; unknown aliases fall back to Sonnet so a stale
// mention never crashes the runner.
func TestResolveModel(t *testing.T) {
	cfg := &config.Config{BotModels: config.DefaultBotModels()}

	cases := []struct {
		name  string
		cfg   *config.Config
		alias string
		want  string
	}{
		{"empty alias → sonnet default", cfg, "", claudeModelSonnet},
		{"opus", cfg, "opus", claudeModelOpus},
		{"sonnet", cfg, "sonnet", claudeModelSonnet},
		{"unknown alias → sonnet fallback", cfg, "haiku", claudeModelSonnet},
		{"nil cfg, empty alias", nil, "", claudeModelSonnet},
		{"nil cfg, opus alias", nil, "opus", claudeModelOpus},
		{"nil cfg, unknown alias", nil, "haiku", claudeModelSonnet},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveModel(tc.cfg, tc.alias)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestResolveModel_ConfigOverride verifies that a user-supplied BotModels
// override (e.g. an updated model release) takes precedence over the
// built-in fallback constants.
func TestResolveModel_ConfigOverride(t *testing.T) {
	cfg := &config.Config{BotModels: map[string]string{
		"opus":   "claude-opus-future",
		"sonnet": "claude-sonnet-future",
	}}
	assert.Equal(t, "claude-opus-future", ResolveModel(cfg, "opus"))
	assert.Equal(t, "claude-sonnet-future", ResolveModel(cfg, "sonnet"))
	assert.Equal(t, "claude-sonnet-future", ResolveModel(cfg, ""))
}

// TestResolveModel_EmptyConfigValueFallsBack ensures an explicit empty
// string in BotModels is treated as "not configured" rather than passed
// through as `--model ""` (which `claude -p` would reject).
func TestResolveModel_EmptyConfigValueFallsBack(t *testing.T) {
	cfg := &config.Config{BotModels: map[string]string{"opus": ""}}
	assert.Equal(t, claudeModelOpus, ResolveModel(cfg, "opus"))
}

// TestResolvePoolPhaseModel covers #364 phase-default model resolution for
// pool spawner. Both QA and Review default to opus; cfg.ModelQA /
// ModelReview override; nil cfg falls back to opus.
func TestResolvePoolPhaseModel(t *testing.T) {
	cases := []struct {
		name       string
		cfg        *config.Config
		phaseAlias string
		want       string
	}{
		{"qa default → opus", &config.Config{ModelQA: "claude-opus-4-7"}, "qa", claudeModelOpus},
		{"review default → opus", &config.Config{ModelReview: "claude-opus-4-7"}, "review", claudeModelOpus},
		{"nil cfg qa → opus fallback", nil, "qa", claudeModelOpus},
		{"nil cfg review → opus fallback", nil, "review", claudeModelOpus},
		{"unknown phase → opus fallback", &config.Config{ModelQA: "claude-opus-4-7"}, "unknown", claudeModelOpus},
		{"cfg override qa", &config.Config{ModelQA: "claude-sonnet-4-6"}, "qa", claudeModelSonnet},
		{"cfg override review", &config.Config{ModelReview: "claude-sonnet-4-6"}, "review", claudeModelSonnet},
		{"empty ModelQA falls back to opus", &config.Config{ModelQA: ""}, "qa", claudeModelOpus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolvePoolPhaseModel(tc.cfg, tc.phaseAlias)
			assert.Equal(t, tc.want, got)
		})
	}
}
