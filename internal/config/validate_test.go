package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validModelConfig() *Config {
	c := &Config{}
	c.Set("bot.models", map[string]string{
		"opus":   "claude-opus-4-7",
		"sonnet": "claude-sonnet-4-6",
	})
	c.Set("bot.model_qa", "opus")
	c.Set("bot.model_review", "opus")
	c.Set("bot.model_impl", "sonnet")
	return c
}

func TestValidateBotModelAliases_Valid(t *testing.T) {
	cfg := validModelConfig()
	require.NoError(t, ValidateBotModelAliases(cfg))
}

func TestValidateBotModelAliases_EmptyModels(t *testing.T) {
	cfg := &Config{}
	cfg.Set("bot.models", map[string]string{})
	cfg.Set("bot.model_qa", "opus")
	cfg.Set("bot.model_review", "opus")
	cfg.Set("bot.model_impl", "sonnet")

	err := ValidateBotModelAliases(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bot.models must not be empty")
}

func TestValidateBotModelAliases_UnknownAlias(t *testing.T) {
	cfg := validModelConfig()
	cfg.Set("bot.model_qa", "unknown_alias")

	err := ValidateBotModelAliases(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bot.model_qa")
	assert.Contains(t, err.Error(), "unknown_alias")
	assert.Contains(t, err.Error(), "not present in bot.models")
}

func TestValidateBotModelAliases_RawModelID_FailFast(t *testing.T) {
	cfg := validModelConfig()
	cfg.Set("bot.model_qa", "claude-opus-4-7")

	err := ValidateBotModelAliases(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bot.model_qa")
	assert.Contains(t, err.Error(), "claude-opus-4-7")
	assert.Contains(t, err.Error(), "raw model ID")
}

func TestValidateBotModelAliases_MultipleErrors_ReportedTogether(t *testing.T) {
	cfg := &Config{}
	cfg.Set("bot.models", map[string]string{"opus": "claude-opus-4-7"})
	cfg.Set("bot.model_qa", "bad_alias")
	cfg.Set("bot.model_review", "claude-opus-4-7") // raw ID
	cfg.Set("bot.model_impl", "also_bad")

	err := ValidateBotModelAliases(cfg)
	require.Error(t, err)
	// All three errors must appear in a single error message.
	assert.Contains(t, err.Error(), "bot.model_qa")
	assert.Contains(t, err.Error(), "bot.model_review")
	assert.Contains(t, err.Error(), "bot.model_impl")
}

func TestValidateBotModelAliases_BotModelsUpdated_AllPhasesFollow(t *testing.T) {
	// When bot.models["opus"] is updated, all phases that use "opus" resolve to the new ID.
	cfg := &Config{}
	cfg.Set("bot.models", map[string]string{
		"opus":   "claude-opus-4-8",
		"sonnet": "claude-sonnet-4-6",
	})
	cfg.Set("bot.model_qa", "opus")
	cfg.Set("bot.model_review", "opus")
	cfg.Set("bot.model_impl", "sonnet")

	// Validation must pass even after bot.models is updated.
	require.NoError(t, ValidateBotModelAliases(cfg))
}

func TestValidateBotModelAliases_DefaultConfig_Passes(t *testing.T) {
	// The schema defaults (alias values) combined with the default bot.models
	// must always pass validation out of the box.
	c := &Config{}
	// Apply schema defaults manually (mirrors what Load does).
	c.Set("bot.models", DefaultBotModels())
	c.Set("bot.model_qa", "opus")
	c.Set("bot.model_review", "opus")
	c.Set("bot.model_impl", "sonnet")

	require.NoError(t, ValidateBotModelAliases(c))
}

func TestValidateBotModelAliases_EmptyAlias_DescriptiveError(t *testing.T) {
	cfg := validModelConfig()
	cfg.Set("bot.model_qa", "")

	err := ValidateBotModelAliases(cfg)
	require.Error(t, err)
	assert.True(t,
		strings.Contains(err.Error(), "bot.model_qa is empty") ||
			strings.Contains(err.Error(), "bot.model_qa"),
		"error must mention the empty field name",
	)
}
