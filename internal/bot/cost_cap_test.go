package bot

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// TestCostCap_Allow_BelowThreshold asserts a fresh thread under the cap
// is allowed.
func TestCostCap_Allow_BelowThreshold(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(QuotaState{
		TotalInputTokens:  100_000,
		TotalOutputTokens: 50_000,
	})
	assert.Equal(t, CostCapAllow, d.Action)
}

// TestCostCap_NotifyOnFirstBreach asserts the dispatcher should post a
// notice the first time the cap is exceeded (CostCapNotifiedAt is zero).
func TestCostCap_NotifyOnFirstBreach(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(QuotaState{
		TotalInputTokens: DefaultBotTokenCapInput,
	})
	assert.Equal(t, CostCapSkipNotify, d.Action)
	assert.Equal(t, "input", d.BreachField)
}

// TestCostCap_OutputBreachIsLabelled covers the output cap path so the
// dispatcher's log fields show which limit fired.
func TestCostCap_OutputBreachIsLabelled(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(QuotaState{
		TotalOutputTokens: DefaultBotTokenCapOutput + 1,
	})
	assert.Equal(t, CostCapSkipNotify, d.Action)
	assert.Equal(t, "output", d.BreachField)
}

// TestCostCap_SilentAfterNotify asserts post-notify mentions return
// CostCapSkipSilent so the dispatcher does not double-post.
func TestCostCap_SilentAfterNotify(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(QuotaState{
		TotalInputTokens:  DefaultBotTokenCapInput,
		CostCapNotifiedAt: time.Now(),
	})
	assert.Equal(t, CostCapSkipSilent, d.Action)
}

// TestCostCap_DisabledWhenZero asserts a CostCap with zero limits never
// fires (used by tests that want to exercise other dispatch paths).
func TestCostCap_DisabledWhenZero(t *testing.T) {
	c := CostCap{}
	d := c.Check(QuotaState{
		TotalInputTokens:  10_000_000,
		TotalOutputTokens: 10_000_000,
	})
	assert.Equal(t, CostCapAllow, d.Action)
}

// TestCostCap_FromConfig_OverridesDefaults guards env / toml overrides.
func TestCostCap_FromConfig_OverridesDefaults(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.token_cap_input", 10_000)
		c.Set("bot.token_cap_output", 5_000)
		return c
	}()
	c := CostCapFromConfig(cfg)
	assert.Equal(t, int64(10_000), c.InputTokens)
	assert.Equal(t, int64(5_000), c.OutputTokens)
}

// TestCostCap_FromConfig_FallsBackOnZero asserts zero env values keep
// the default cap rather than disabling it.
func TestCostCap_FromConfig_FallsBackOnZero(t *testing.T) {
	cfg := &config.Config{}
	c := CostCapFromConfig(cfg)
	assert.Equal(t, DefaultBotTokenCapInput, c.InputTokens)
	assert.Equal(t, DefaultBotTokenCapOutput, c.OutputTokens)
}

// TestCostCap_FormatNotice_ContainsActuals asserts the notice exposes
// both the breach values and the configured cap so an operator can
// triage from the GitHub UI alone.
func TestCostCap_FormatNotice_ContainsActuals(t *testing.T) {
	c := DefaultCostCap()
	state := QuotaState{
		TotalInputTokens:  600_000,
		TotalOutputTokens: 50_000,
	}
	body := FormatCostCapNotice(c, state)
	assert.Contains(t, body, "600000")
	assert.Contains(t, body, "500000")
}

// TestCostCapsByMode_FallsBackToModeAgnostic mirrors the throttle
// fallback test for the token cap: per-mode zero must defer to the
// existing mode-agnostic cap so operators who only set the base get
// uniform behavior across every QuotaMode.
func TestCostCapsByMode_FallsBackToModeAgnostic(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.token_cap_input", 1_111)
		c.Set("bot.token_cap_output", 222)
		return c
	}()
	m := CostCapsByMode(cfg)
	for _, mode := range []QuotaMode{QuotaModeQA, QuotaModeIssueOps, QuotaModePROps} {
		assert.Equal(t, int64(1_111), m[mode].InputTokens, "mode %s must inherit base InputTokens", mode)
		assert.Equal(t, int64(222), m[mode].OutputTokens, "mode %s must inherit base OutputTokens", mode)
	}
}

// TestCostCapsByMode_PerModeOverridesOnly asserts the override scope is
// the single mode that supplied it.
func TestCostCapsByMode_PerModeOverridesOnly(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.token_cap_input", 500_000)
		c.Set("bot.token_cap_output", 100_000)
		c.Set("bot.pr_ops_token_cap_input", 50_000)
		c.Set("bot.issue_ops_token_cap_output", 25_000)
		return c
	}()
	m := CostCapsByMode(cfg)
	// Base survives where no override exists.
	assert.Equal(t, int64(500_000), m[QuotaModeQA].InputTokens)
	assert.Equal(t, int64(100_000), m[QuotaModeQA].OutputTokens)
	// Issue Ops overrides OUTPUT only; input stays on base.
	assert.Equal(t, int64(500_000), m[QuotaModeIssueOps].InputTokens)
	assert.Equal(t, int64(25_000), m[QuotaModeIssueOps].OutputTokens)
	// PR Ops overrides INPUT only; output stays on base.
	assert.Equal(t, int64(50_000), m[QuotaModePROps].InputTokens)
	assert.Equal(t, int64(100_000), m[QuotaModePROps].OutputTokens)
}

// TestCostCap_Validate guards the validator.
func TestCostCap_Validate(t *testing.T) {
	require.Error(t, CostCap{InputTokens: -1}.Validate())
	require.Error(t, CostCap{OutputTokens: -1}.Validate())
	require.NoError(t, DefaultCostCap().Validate())
}
