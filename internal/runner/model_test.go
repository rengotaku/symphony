package runner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func cfgWithModels(models map[string]string) *config.Config {
	c := &config.Config{}
	c.Set("bot.models", models)
	return c
}

// cfgWithPhaseAliases creates a config where bot.model_* hold alias keys
// and bot.models holds the alias→modelID map.
func cfgWithPhaseAliases(qaAlias, reviewAlias, implAlias string, models map[string]string) *config.Config {
	c := &config.Config{}
	c.Set("bot.models", models)
	if qaAlias != "" {
		c.Set("bot.model_qa", qaAlias)
	}
	if reviewAlias != "" {
		c.Set("bot.model_review", reviewAlias)
	}
	if implAlias != "" {
		c.Set("bot.model_impl", implAlias)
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
	assert.Equal(t, "claude-sonnet-future", ResolveModel(cfg, ""))
}

func TestResolveModel_EmptyConfigValueFallsBack(t *testing.T) {
	cfg := cfgWithModels(map[string]string{"opus": ""})
	assert.Equal(t, claudeModelOpus, ResolveModel(cfg, "opus"))
}

func TestResolvePoolPhaseModel(t *testing.T) {
	stdModels := config.DefaultBotModels()

	cases := []struct {
		name       string
		cfg        *config.Config
		phaseAlias string
		wantModel  string
		wantErr    bool
	}{
		{
			name:       "qa alias=opus → opus model ID",
			cfg:        cfgWithPhaseAliases("opus", "", "", stdModels),
			phaseAlias: "qa",
			wantModel:  claudeModelOpus,
		},
		{
			name:       "review alias=opus → opus model ID",
			cfg:        cfgWithPhaseAliases("", "opus", "", stdModels),
			phaseAlias: "review",
			wantModel:  claudeModelOpus,
		},
		{
			name:       "impl alias=sonnet → sonnet model ID",
			cfg:        cfgWithPhaseAliases("", "", "sonnet", stdModels),
			phaseAlias: "impl",
			wantModel:  claudeModelSonnet,
		},
		{
			name:       "qa alias=sonnet → sonnet model ID (override)",
			cfg:        cfgWithPhaseAliases("sonnet", "", "", stdModels),
			phaseAlias: "qa",
			wantModel:  claudeModelSonnet,
		},
		{
			name:       "nil cfg → error",
			cfg:        nil,
			phaseAlias: "qa",
			wantErr:    true,
		},
		{
			name:       "unknown alias → error",
			cfg:        cfgWithPhaseAliases("unknown", "", "", stdModels),
			phaseAlias: "qa",
			wantErr:    true,
		},
		{
			name:       "raw model ID as alias → error (not in bot.models)",
			cfg:        cfgWithPhaseAliases("claude-opus-4-7", "", "", stdModels),
			phaseAlias: "qa",
			wantErr:    true,
		},
		{
			name:       "empty alias → error",
			cfg:        cfgWithPhaseAliases("", "", "", stdModels),
			phaseAlias: "qa",
			wantErr:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolvePoolPhaseModel(tc.cfg, tc.phaseAlias)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantModel, got)
		})
	}
}

func TestResolvePoolPhaseModel_FollowsBotModels(t *testing.T) {
	// When bot.models["opus"] is updated, all three phases should return the new ID.
	models := map[string]string{
		"opus":   "claude-opus-4-8",
		"sonnet": "claude-sonnet-4-6",
	}
	cfg := cfgWithPhaseAliases("opus", "opus", "sonnet", models)

	qaModel, err := ResolvePoolPhaseModel(cfg, "qa")
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-4-8", qaModel)

	reviewModel, err := ResolvePoolPhaseModel(cfg, "review")
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-4-8", reviewModel)

	implModel, err := ResolvePoolPhaseModel(cfg, "impl")
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-4-6", implModel)
}

func TestResolveBotModel(t *testing.T) {
	cfg := &config.Config{}
	cfg.Set("bot.models", config.DefaultBotModels())
	cfg.Set("bot.model_qa", "opus")
	cfg.Set("bot.model_review", "opus")
	cfg.Set("bot.model_impl", "sonnet")

	cases := []struct {
		name       string
		modelAlias string
		poolPhase  string
		want       string
		wantErr    bool
	}{
		{
			name:       "alias=opus, phase=qa → opus (alias wins)",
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
			name:       "alias='', phase=qa → opus (phase alias resolves)",
			modelAlias: "",
			poolPhase:  "qa",
			want:       claudeModelOpus,
		},
		{
			name:       "alias='', phase=review → opus (phase alias resolves)",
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
			got, err := resolveBotModel(cfg, tc.modelAlias, tc.poolPhase)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
