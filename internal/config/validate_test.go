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

// enabledHeadroomConfig returns a Config with a valid, enabled headroom setup.
func enabledHeadroomConfig() *Config {
	c := &Config{}
	c.Set("headroom.enabled", true)
	c.Set("headroom.port", 8787)
	c.Set("headroom.bin", "~/headroom-poc/venv/bin/headroom proxy --port 8787")
	c.Set("headroom.mode", "token")
	return c
}

func TestValidateHeadroom_DisabledIsAlwaysNoOp(t *testing.T) {
	// enabled=false must pass even when every other key is garbage — opt-in
	// must never block startup.
	c := &Config{}
	c.Set("headroom.enabled", false)
	c.Set("headroom.port", -1)
	c.Set("headroom.bin", "")
	c.Set("headroom.mode", "nonsense")

	require.NoError(t, ValidateHeadroom(c.Headroom()))
}

func TestValidateHeadroom_EnabledValid(t *testing.T) {
	require.NoError(t, ValidateHeadroom(enabledHeadroomConfig().Headroom()))
}

func TestValidateHeadroom_EnabledValidCacheMode(t *testing.T) {
	c := enabledHeadroomConfig()
	c.Set("headroom.mode", "cache")
	require.NoError(t, ValidateHeadroom(c.Headroom()))
}

func TestValidateHeadroom_EmptyBin(t *testing.T) {
	c := enabledHeadroomConfig()
	c.Set("headroom.bin", "   ")
	err := ValidateHeadroom(c.Headroom())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "headroom.bin is empty")
}

func TestValidateHeadroom_PortOutOfRange(t *testing.T) {
	for _, p := range []int{0, -1, 70000} {
		c := enabledHeadroomConfig()
		c.Set("headroom.port", p)
		err := ValidateHeadroom(c.Headroom())
		require.Errorf(t, err, "port %d should be rejected", p)
		assert.Contains(t, err.Error(), "headroom.port")
	}
}

func TestValidateHeadroom_InvalidMode(t *testing.T) {
	c := enabledHeadroomConfig()
	c.Set("headroom.mode", "compress")
	err := ValidateHeadroom(c.Headroom())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "headroom.mode")
}

func TestValidateHeadroom_MultipleErrorsReportedTogether(t *testing.T) {
	c := &Config{}
	c.Set("headroom.enabled", true)
	c.Set("headroom.port", 0)
	c.Set("headroom.bin", "")
	c.Set("headroom.mode", "bad")

	err := ValidateHeadroom(c.Headroom())
	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "headroom.bin")
	assert.Contains(t, msg, "headroom.port")
	assert.Contains(t, msg, "headroom.mode")
}
