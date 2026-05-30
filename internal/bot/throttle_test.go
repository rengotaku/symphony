package bot

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// TestThrottle_Allow_ZeroState asserts the very first turn for a new
// thread is always allowed and rolls a fresh window.
func TestThrottle_Allow_ZeroState(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := DefaultThrottle()

	d := tt.Check(QuotaState{}, now)
	assert.Equal(t, ThrottleAllow, d.Action)
	assert.True(t, d.WindowRolled, "first turn rolls a fresh window")
	assert.Equal(t, now, d.NextWindowStartedAt)
	assert.Equal(t, 1, d.NextTurnsInWindow)
}

// TestThrottle_Cooldown_Skips guards the 60s cooldown.
func TestThrottle_Cooldown_Skips(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := DefaultThrottle()
	state := QuotaState{
		LastResponseAt: now.Add(-30 * time.Second),
	}
	d := tt.Check(state, now)
	assert.Equal(t, ThrottleSkipCooldown, d.Action)
	assert.Equal(t, "cooldown", d.Reason)
}

// TestThrottle_PastCooldown_Allows asserts that once the cooldown
// elapses the next turn proceeds normally.
func TestThrottle_PastCooldown_Allows(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := DefaultThrottle()
	state := QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   3,
	}
	d := tt.Check(state, now)
	assert.Equal(t, ThrottleAllow, d.Action)
	assert.Equal(t, 4, d.NextTurnsInWindow)
	assert.Equal(t, state.WindowStartedAt, d.NextWindowStartedAt, "active window must not roll")
}

// TestThrottle_TurnCap_Skips_AndReportsWarningFlag asserts that exceeding
// the per-window turn limit returns ThrottleSkipTurnCap and surfaces
// whether the warning has already been posted so the dispatcher can
// post-once.
func TestThrottle_TurnCap_Skips_AndReportsWarningFlag(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := DefaultThrottle()

	// First breach: warning has not been posted.
	state := QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	}
	d := tt.Check(state, now)
	assert.Equal(t, ThrottleSkipTurnCap, d.Action)
	assert.False(t, d.WarningAlreadyPosted)

	// Same state but warning was posted earlier in the window.
	state.WarningPostedAt = now.Add(-30 * time.Minute)
	d = tt.Check(state, now)
	assert.Equal(t, ThrottleSkipTurnCap, d.Action)
	assert.True(t, d.WarningAlreadyPosted)
}

// TestThrottle_WindowExpired_Rolls asserts that crossing WindowWidth
// after WindowStartedAt resets the counter and lets the turn through.
func TestThrottle_WindowExpired_Rolls(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := DefaultThrottle()
	state := QuotaState{
		LastResponseAt:  now.Add(-2 * time.Hour),
		WindowStartedAt: now.Add(-25 * time.Hour),
		TurnsInWindow:   DefaultBotMaxTurns,
	}
	d := tt.Check(state, now)
	assert.Equal(t, ThrottleAllow, d.Action)
	assert.True(t, d.WindowRolled)
	assert.Equal(t, now, d.NextWindowStartedAt)
	assert.Equal(t, 1, d.NextTurnsInWindow)
}

// TestThrottle_DisabledMaxTurns_AlwaysAllows asserts MaxTurns=0 disables
// the turn-count guard (cooldown still applies).
func TestThrottle_DisabledMaxTurns_AlwaysAllows(t *testing.T) {
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	tt := Throttle{Cooldown: time.Minute, MaxTurns: 0, WindowWidth: 24 * time.Hour}
	state := QuotaState{
		LastResponseAt:  now.Add(-2 * time.Minute),
		WindowStartedAt: now.Add(-time.Hour),
		TurnsInWindow:   1_000_000, // would otherwise trigger turn cap
	}
	d := tt.Check(state, now)
	assert.Equal(t, ThrottleAllow, d.Action)
}

// TestThrottle_FromConfig_OverridesDefaults asserts ThrottleFromConfig
// honors operator overrides from config.Config.
func TestThrottle_FromConfig_OverridesDefaults(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.cooldown", 90*time.Second)
		c.Set("bot.max_turns_per_window", 5)
		c.Set("bot.turn_window", 12*time.Hour)
		return c
	}()
	tt := ThrottleFromConfig(cfg)
	assert.Equal(t, 90*time.Second, tt.Cooldown)
	assert.Equal(t, 5, tt.MaxTurns)
	assert.Equal(t, 12*time.Hour, tt.WindowWidth)
}

// TestThrottle_FromConfig_FallsBackOnZero asserts zero values do not
// silently disable the guard.
func TestThrottle_FromConfig_FallsBackOnZero(t *testing.T) {
	cfg := &config.Config{} // zero values
	tt := ThrottleFromConfig(cfg)
	assert.Equal(t, DefaultBotCooldown, tt.Cooldown)
	assert.Equal(t, DefaultBotMaxTurns, tt.MaxTurns)
	assert.Equal(t, DefaultBotTurnWindow, tt.WindowWidth)
}

// TestThrottlesByMode_FallsBackToModeAgnostic asserts that an unset
// per-mode override (#60) falls back to the existing mode-agnostic
// MaxTurns. This is the #60 back-compat guarantee: an operator who has
// only configured `max_turns_per_window` continues to get the same cap
// applied to every mode.
func TestThrottlesByMode_FallsBackToModeAgnostic(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.cooldown", 90*time.Second)
		c.Set("bot.max_turns_per_window", 11)
		c.Set("bot.turn_window", 12*time.Hour)
		return c
	}()
	m := ThrottlesByMode(cfg)
	require.Contains(t, m, QuotaModeQA)
	require.Contains(t, m, QuotaModeIssueOps)
	require.Contains(t, m, QuotaModePROps)
	for _, mode := range []QuotaMode{QuotaModeQA, QuotaModeIssueOps, QuotaModePROps} {
		assert.Equal(t, 11, m[mode].MaxTurns, "mode %s must inherit base MaxTurns when override is zero", mode)
		assert.Equal(t, 90*time.Second, m[mode].Cooldown)
		assert.Equal(t, 12*time.Hour, m[mode].WindowWidth)
	}
}

// TestThrottlesByMode_PerModeOverridesOnly asserts that a per-mode
// override applies to that mode only — the other two stay on the base.
func TestThrottlesByMode_PerModeOverridesOnly(t *testing.T) {
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("bot.max_turns_per_window", 20)
		c.Set("bot.turn_window", 24*time.Hour)
		c.Set("bot.pr_ops_max_turns_per_window", 3) /* tight cap on PR Ops only */
		return c
	}()
	m := ThrottlesByMode(cfg)
	assert.Equal(t, 20, m[QuotaModeQA].MaxTurns)
	assert.Equal(t, 20, m[QuotaModeIssueOps].MaxTurns)
	assert.Equal(t, 3, m[QuotaModePROps].MaxTurns, "pr_ops override must not bleed into other modes")
}

// TestThrottle_Validate_RejectsImpossibleConfig guards the validator.
func TestThrottle_Validate_RejectsImpossibleConfig(t *testing.T) {
	require.Error(t, Throttle{Cooldown: -1}.Validate())
	require.Error(t, Throttle{MaxTurns: -1}.Validate())
	require.Error(t, Throttle{WindowWidth: -1}.Validate())
	require.Error(t, Throttle{MaxTurns: 5, WindowWidth: 0}.Validate())
	require.NoError(t, DefaultThrottle().Validate())
}
