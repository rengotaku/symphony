package runner

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"symphony/internal/config"
)

func cfgWithModels(models map[string]string) *config.Config {
	c := &config.Config{}
	c.Set("bot.models", models)
	return c
}

func cfgWithPhaseModels(qa, review string) *config.Config {
	c := &config.Config{}
	if qa != "" {
		c.Set("bot.model_qa", qa)
	}
	if review != "" {
		c.Set("bot.model_review", review)
	}
	return c
}

func TestResolveModel(t *testing.T) {
	cfg := cfgWithModels(config.DefaultBotModels())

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

func TestResolveModel_ConfigOverride(t *testing.T) {
	cfg := cfgWithModels(map[string]string{
		"opus":   "claude-opus-future",
		"sonnet": "claude-sonnet-future",
	})
	assert.Equal(t, "claude-opus-future", ResolveModel(cfg, "opus"))
	assert.Equal(t, "claude-sonnet-future", ResolveModel(cfg, "sonnet"))
	assert.Equal(t, "claude-sonnet-future", ResolveModel(cfg, ""))
}

func TestResolveModel_EmptyConfigValueFallsBack(t *testing.T) {
	cfg := cfgWithModels(map[string]string{"opus": ""})
	assert.Equal(t, claudeModelOpus, ResolveModel(cfg, "opus"))
}

func TestResolvePoolPhaseModel(t *testing.T) {
	cases := []struct {
		name       string
		cfg        *config.Config
		phaseAlias string
		want       string
	}{
		{"qa default → opus", cfgWithPhaseModels("claude-opus-4-7", ""), "qa", claudeModelOpus},
		{"review default → opus", cfgWithPhaseModels("", "claude-opus-4-7"), "review", claudeModelOpus},
		{"nil cfg qa → opus fallback", nil, "qa", claudeModelOpus},
		{"nil cfg review → opus fallback", nil, "review", claudeModelOpus},
		{"unknown phase → opus fallback", cfgWithPhaseModels("claude-opus-4-7", ""), "unknown", claudeModelOpus},
		{"cfg override qa", cfgWithPhaseModels("claude-sonnet-4-6", ""), "qa", claudeModelSonnet},
		{"cfg override review", cfgWithPhaseModels("", "claude-sonnet-4-6"), "review", claudeModelSonnet},
		{"empty ModelQA falls back to opus", cfgWithPhaseModels("", ""), "qa", claudeModelOpus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolvePoolPhaseModel(tc.cfg, tc.phaseAlias)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestResolveBotModel(t *testing.T) {
	cfg := &config.Config{}
	cfg.Set("bot.models", config.DefaultBotModels())
	cfg.Set("bot.model_qa", "claude-opus-4-7")
	cfg.Set("bot.model_review", "claude-opus-4-7")

	cases := []struct {
		name       string
		modelAlias string
		poolPhase  string
		want       string
	}{
		{
			name:       "alias=opus, phase=qa → opus",
			modelAlias: "opus",
			poolPhase:  "qa",
			want:       claudeModelOpus,
		},
		{
			name:       "alias=sonnet, phase=review → sonnet (alias wins)",
			modelAlias: "sonnet",
			poolPhase:  "review",
			want:       claudeModelSonnet,
		},
		{
			name:       "alias='', phase=qa → opus (pool default)",
			modelAlias: "",
			poolPhase:  "qa",
			want:       claudeModelOpus,
		},
		{
			name:       "alias='', phase=review → opus (pool default)",
			modelAlias: "",
			poolPhase:  "review",
			want:       claudeModelOpus,
		},
		{
			name:       "alias='', phase='' → sonnet (legacy default)",
			modelAlias: "",
			poolPhase:  "",
			want:       claudeModelSonnet,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveBotModel(cfg, tc.modelAlias, tc.poolPhase)
			assert.Equal(t, tc.want, got)
		})
	}
}
