package bot

import (
	"errors"
	"fmt"
	"time"

	"symphony/internal/config"
)

// ThrottleFromConfig maps the env / toml-driven config knobs into a
// Throttle. Zero / negative values fall back to the spec defaults so an
// operator who only overrides one field does not unintentionally disable
// the others.
//
// This is the mode-agnostic constructor; see ThrottlesByMode for the
// per-mode (#60) version that the dispatcher consumes.
func ThrottleFromConfig(cfg *config.Config) Throttle {
	t := DefaultThrottle()
	if cfg == nil {
		return t
	}
	if cfg.GetDuration("bot.cooldown") > 0 {
		t.Cooldown = cfg.GetDuration("bot.cooldown")
	}
	if cfg.GetInt("bot.max_turns_per_window") > 0 {
		t.MaxTurns = cfg.GetInt("bot.max_turns_per_window")
	}
	if cfg.GetDuration("bot.turn_window") > 0 {
		t.WindowWidth = cfg.GetDuration("bot.turn_window")
	}
	return t
}

// ThrottlesByMode builds the per-mode Throttle map the dispatcher uses to
// gate cap counters by Mode. The base (mode-agnostic) Throttle is taken
// from ThrottleFromConfig; per-mode `..._max_turns_per_window` overrides
// only the MaxTurns field when explicitly set to a positive value. When the
// per-mode key is unset (0), the base value is used — this deference is the
// intended behavior documented in the schema Description for each per-mode key
// (see internal/config/schema.go). Cooldown and WindowWidth stay shared so a
// tight cooldown does not silently fragment by mode.
//
// All three QuotaModes are always populated so callers never have to
// nil-check on map miss.
func ThrottlesByMode(cfg *config.Config) map[QuotaMode]Throttle {
	base := ThrottleFromConfig(cfg)
	out := map[QuotaMode]Throttle{
		QuotaModeQA:       base,
		QuotaModeIssueOps: base,
		QuotaModePROps:    base,
	}
	if cfg == nil {
		return out
	}
	for _, p := range []struct {
		mode QuotaMode
		max  int
	}{
		{QuotaModeQA, cfg.GetInt("bot.qa_max_turns_per_window")},
		{QuotaModeIssueOps, cfg.GetInt("bot.issue_ops_max_turns_per_window")},
		{QuotaModePROps, cfg.GetInt("bot.pr_ops_max_turns_per_window")},
	} {
		if p.max > 0 {
			t := out[p.mode]
			t.MaxTurns = p.max
			out[p.mode] = t
		}
	}
	return out
}

// Throttle gates per-thread Q&A invocations against a short-burst cooldown
// and a rolling 24h turn-count cap. It is purely advisory — callers feed
// it the current ThreadState and the wall-clock time, and act on the
// returned ThrottleDecision (skip, post warning once, etc.).
//
// Defaults match the issue #21 spec: 60s cooldown, 20 turns / 24h. Both
// override via config so operators can ramp limits up or down without a
// code change.
//
// #89 scope note: Throttle.Check is invoked ONLY from the bot dispatcher
// (bot/dispatch.go::checkGuards). The flow runner
// (internal/runner/runner.go) never consults this throttle — the cooldown
// is a "shut the bot up for 60s after the last reply" knob, which is
// meaningless for project-driven flow dispatch. Concretely: a 🛑 reaction
// that triggers a cooldown on a Q&A turn does NOT block the flow runner
// from picking up the same issue when its Project status transitions to
// In Progress.
type Throttle struct {
	Cooldown    time.Duration
	MaxTurns    int
	WindowWidth time.Duration
}

// DefaultThrottle returns the spec defaults: 60s cooldown, 20 turns / 24h.
func DefaultThrottle() Throttle {
	return Throttle{
		Cooldown:    DefaultBotCooldown,
		MaxTurns:    DefaultBotMaxTurns,
		WindowWidth: DefaultBotTurnWindow,
	}
}

// Spec defaults pulled out as exported constants so the daemon wiring can
// reuse them when no config override is set.
const (
	DefaultBotCooldown   = 60 * time.Second
	DefaultBotMaxTurns   = 20
	DefaultBotTurnWindow = 24 * time.Hour
)

// ThrottleAction enumerates the dispatcher's options for a throttled turn.
type ThrottleAction int

const (
	// ThrottleAllow is the happy path: the dispatcher proceeds with the run.
	ThrottleAllow ThrottleAction = iota
	// ThrottleSkipCooldown indicates the previous response is too recent.
	// The dispatcher silently drops the mention; user-facing noise is
	// avoided since cooldown skips happen in rapid-fire situations where
	// extra comments would just compound the burst.
	ThrottleSkipCooldown
	// ThrottleSkipTurnCap indicates the per-window turn budget is exhausted.
	// The dispatcher posts a one-off warning when WarningPostedAt is zero,
	// then drops the mention.
	ThrottleSkipTurnCap
)

// ThrottleDecision is what Throttle.Check returns. Reason is a short tag
// suitable for log fields (no whitespace). NextWindowStartedAt /
// NextTurnsInWindow describe the rolling-window roll-over the dispatcher
// must persist when it commits a turn — the throttle does not write
// anywhere itself.
type ThrottleDecision struct {
	Action               ThrottleAction
	Reason               string
	WindowRolled         bool
	NextWindowStartedAt  time.Time
	NextTurnsInWindow    int
	WarningAlreadyPosted bool
}

// Check evaluates state at wall-clock now against the throttle limits.
//
// Window roll-over: when WindowStartedAt is zero (first turn ever) or the
// window has elapsed since WindowStartedAt, NextWindowStartedAt is set to
// `now` and NextTurnsInWindow starts at 1 — the caller still records this
// turn. Otherwise NextWindowStartedAt is preserved and NextTurnsInWindow is
// the existing count + 1.
//
// Cooldown is checked against LastResponseAt only; LastPolledAt is the
// cursor for the comment poller and unrelated.
func (t Throttle) Check(state QuotaState, now time.Time) ThrottleDecision {
	if t.Cooldown > 0 && !state.LastResponseAt.IsZero() {
		if now.Sub(state.LastResponseAt) < t.Cooldown {
			return ThrottleDecision{
				Action: ThrottleSkipCooldown,
				Reason: "cooldown",
			}
		}
	}

	rolled := false
	windowStart := state.WindowStartedAt
	turns := state.TurnsInWindow
	if windowStart.IsZero() || now.Sub(windowStart) >= t.WindowWidth {
		windowStart = now
		turns = 0
		rolled = true
	}

	if t.MaxTurns > 0 && turns >= t.MaxTurns {
		return ThrottleDecision{
			Action:               ThrottleSkipTurnCap,
			Reason:               "turn_cap",
			NextWindowStartedAt:  windowStart,
			NextTurnsInWindow:    turns,
			WarningAlreadyPosted: !state.WarningPostedAt.IsZero(),
		}
	}

	return ThrottleDecision{
		Action:              ThrottleAllow,
		Reason:              "allow",
		WindowRolled:        rolled,
		NextWindowStartedAt: windowStart,
		NextTurnsInWindow:   turns + 1,
	}
}

// Validate sanity-checks the configured limits. Returns nil when defaults
// are in effect (zero values trigger DefaultThrottle behavior in callers).
func (t Throttle) Validate() error {
	if t.Cooldown < 0 {
		return errors.New("throttle: cooldown must be non-negative")
	}
	if t.MaxTurns < 0 {
		return errors.New("throttle: max turns must be non-negative")
	}
	if t.WindowWidth < 0 {
		return errors.New("throttle: window width must be non-negative")
	}
	if t.MaxTurns > 0 && t.WindowWidth == 0 {
		return errors.New("throttle: max turns set but window width is zero")
	}
	return nil
}

// FormatTurnCapWarning is the body posted once when a thread exceeds the
// rolling 24h turn cap. Kept here so dispatch tests can assert against the
// exact string without importing the dispatcher's prompt builder.
func FormatTurnCapWarning(t Throttle) string {
	w := t.WindowWidth
	if w == 0 {
		w = DefaultBotTurnWindow
	}
	maxTurns := t.MaxTurns
	if maxTurns == 0 {
		maxTurns = DefaultBotMaxTurns
	}
	return fmt.Sprintf("⚠️ このスレッドの直近 %s 以内の応答数が上限 (%d 回) に達したため、しばらく応答を停止します。ウィンドウが切れた次のメンションから再開します。", humanDuration(w), maxTurns)
}

func humanDuration(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		days := d / (24 * time.Hour)
		return fmt.Sprintf("%d日", days)
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%d時間", d/time.Hour)
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d分", d/time.Minute)
	}
	return d.String()
}
