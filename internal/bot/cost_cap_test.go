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
	d := c.Check(ThreadState{
		TotalInputTokens:  100_000,
		TotalOutputTokens: 50_000,
	})
	assert.Equal(t, CostCapAllow, d.Action)
}

// TestCostCap_NotifyOnFirstBreach asserts the dispatcher should post a
// notice the first time the cap is exceeded (CostCapNotifiedAt is zero).
func TestCostCap_NotifyOnFirstBreach(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(ThreadState{
		TotalInputTokens: DefaultBotTokenCapInput,
	})
	assert.Equal(t, CostCapSkipNotify, d.Action)
	assert.Equal(t, "input", d.BreachField)
}

// TestCostCap_OutputBreachIsLabelled covers the output cap path so the
// dispatcher's log fields show which limit fired.
func TestCostCap_OutputBreachIsLabelled(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(ThreadState{
		TotalOutputTokens: DefaultBotTokenCapOutput + 1,
	})
	assert.Equal(t, CostCapSkipNotify, d.Action)
	assert.Equal(t, "output", d.BreachField)
}

// TestCostCap_SilentAfterNotify asserts post-notify mentions return
// CostCapSkipSilent so the dispatcher does not double-post.
func TestCostCap_SilentAfterNotify(t *testing.T) {
	c := DefaultCostCap()
	d := c.Check(ThreadState{
		TotalInputTokens:  DefaultBotTokenCapInput,
		CostCapNotifiedAt: time.Now(),
	})
	assert.Equal(t, CostCapSkipSilent, d.Action)
}

// TestCostCap_DisabledWhenZero asserts a CostCap with zero limits never
// fires (used by tests that want to exercise other dispatch paths).
func TestCostCap_DisabledWhenZero(t *testing.T) {
	c := CostCap{}
	d := c.Check(ThreadState{
		TotalInputTokens:  10_000_000,
		TotalOutputTokens: 10_000_000,
	})
	assert.Equal(t, CostCapAllow, d.Action)
}

// TestCostCap_FromConfig_OverridesDefaults guards env / toml overrides.
func TestCostCap_FromConfig_OverridesDefaults(t *testing.T) {
	cfg := &config.Config{
		BotTokenCapInput:  10_000,
		BotTokenCapOutput: 5_000,
	}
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
	state := ThreadState{
		TotalInputTokens:  600_000,
		TotalOutputTokens: 50_000,
	}
	body := FormatCostCapNotice(c, state)
	assert.Contains(t, body, "600000")
	assert.Contains(t, body, "500000")
}

// TestCostCap_Validate guards the validator.
func TestCostCap_Validate(t *testing.T) {
	require.Error(t, CostCap{InputTokens: -1}.Validate())
	require.Error(t, CostCap{OutputTokens: -1}.Validate())
	require.NoError(t, DefaultCostCap().Validate())
}
