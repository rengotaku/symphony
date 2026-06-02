package bot

import (
	"errors"
	"fmt"

	"symphony/internal/config"
)

// CostCapFromConfig maps the env / toml-driven config knobs into a
// CostCap. Zero / negative values fall back to the spec defaults so an
// operator who only overrides one cap does not accidentally remove the
// other.
//
// This is the mode-agnostic constructor; see CostCapsByMode for the
// per-mode (#60) version that the dispatcher consumes.
func CostCapFromConfig(cfg *config.Config) CostCap {
	c := DefaultCostCap()
	if cfg == nil {
		return c
	}
	if cfg.GetInt64("bot.token_cap_input") > 0 {
		c.InputTokens = cfg.GetInt64("bot.token_cap_input")
	}
	if cfg.GetInt64("bot.token_cap_output") > 0 {
		c.OutputTokens = cfg.GetInt64("bot.token_cap_output")
	}
	return c
}

// CostCapsByMode builds the per-mode CostCap map the dispatcher uses to
// gate token budgets by Mode. The base (mode-agnostic) cap is taken from
// CostCapFromConfig; per-mode `..._token_cap_input/output` overrides replace
// the corresponding field only when explicitly set to a positive value. When a
// per-mode key is unset (0), the base value is used — this deference is the
// intended behavior documented in the schema Description for each per-mode key
// (see internal/config/schema.go). All three QuotaModes are always populated.
func CostCapsByMode(cfg *config.Config) map[QuotaMode]CostCap {
	base := CostCapFromConfig(cfg)
	out := map[QuotaMode]CostCap{
		QuotaModeQA:       base,
		QuotaModeIssueOps: base,
		QuotaModePROps:    base,
	}
	if cfg == nil {
		return out
	}
	for _, p := range []struct {
		mode QuotaMode
		in   int64
		out  int64
	}{
		{QuotaModeQA, cfg.GetInt64("bot.qa_token_cap_input"), cfg.GetInt64("bot.qa_token_cap_output")},
		{QuotaModeIssueOps, cfg.GetInt64("bot.issue_ops_token_cap_input"), cfg.GetInt64("bot.issue_ops_token_cap_output")},
		{QuotaModePROps, cfg.GetInt64("bot.pr_ops_token_cap_input"), cfg.GetInt64("bot.pr_ops_token_cap_output")},
	} {
		c := out[p.mode]
		if p.in > 0 {
			c.InputTokens = p.in
		}
		if p.out > 0 {
			c.OutputTokens = p.out
		}
		out[p.mode] = c
	}
	return out
}

// CostCap gates per-thread Q&A invocations against accumulated token usage.
// Once either the input or output budget is exhausted the thread is
// frozen — every subsequent mention is dropped after a single notification
// comment, which the dispatcher posts via FormatCostCapNotice when
// CostCapNotifiedAt is zero.
//
// Defaults match the issue #21 spec (input 500k / output 100k). Both
// override via env (SYMPHONY_BOT_TOKEN_CAP_INPUT,
// SYMPHONY_BOT_TOKEN_CAP_OUTPUT) or config.toml.
type CostCap struct {
	InputTokens  int64
	OutputTokens int64
}

// Defaults pulled out as exported constants so the daemon wiring can fall
// back to them when no override is supplied. The reason for picking
// 500k / 100k specifically is documented in install/config.toml so the
// numbers are not buried in code.
const (
	DefaultBotTokenCapInput  int64 = 500_000
	DefaultBotTokenCapOutput int64 = 100_000
)

// DefaultCostCap returns the spec defaults.
func DefaultCostCap() CostCap {
	return CostCap{
		InputTokens:  DefaultBotTokenCapInput,
		OutputTokens: DefaultBotTokenCapOutput,
	}
}

// CostCapAction is the dispatcher's response when a cap check fires.
type CostCapAction int

const (
	// CostCapAllow lets the dispatcher proceed.
	CostCapAllow CostCapAction = iota
	// CostCapSkipNotify means the cap is exhausted AND no notification has
	// been posted yet — the dispatcher should post FormatCostCapNotice and
	// mark CostCapNotifiedAt before returning.
	CostCapSkipNotify
	// CostCapSkipSilent means the cap is exhausted but the notification
	// was already posted — drop without further chatter.
	CostCapSkipSilent
)

// CostCapDecision pairs the action with the field that tripped the cap so
// the dispatcher can include it in log fields.
type CostCapDecision struct {
	Action      CostCapAction
	Reason      string
	BreachField string // "input" or "output"; empty when allowed
}

// Check evaluates accumulated tokens against the configured caps. A
// non-positive budget is treated as "no cap" — passing CostCap{} disables
// the guard entirely, which is what tests want when they exercise the
// dispatcher's other layers.
func (c CostCap) Check(state QuotaState) CostCapDecision {
	exceededIn := c.InputTokens > 0 && state.TotalInputTokens >= c.InputTokens
	exceededOut := c.OutputTokens > 0 && state.TotalOutputTokens >= c.OutputTokens
	if !exceededIn && !exceededOut {
		return CostCapDecision{Action: CostCapAllow, Reason: "allow"}
	}
	field := "input"
	if exceededOut && !exceededIn {
		field = "output"
	}
	if state.CostCapNotifiedAt.IsZero() {
		return CostCapDecision{
			Action:      CostCapSkipNotify,
			Reason:      "cost_cap",
			BreachField: field,
		}
	}
	return CostCapDecision{
		Action:      CostCapSkipSilent,
		Reason:      "cost_cap",
		BreachField: field,
	}
}

// Validate guards against negative caps; zero is allowed and means
// "unlimited". Negative values almost always indicate a config error.
func (c CostCap) Validate() error {
	if c.InputTokens < 0 {
		return errors.New("cost cap: input tokens must be non-negative")
	}
	if c.OutputTokens < 0 {
		return errors.New("cost cap: output tokens must be non-negative")
	}
	return nil
}

// FormatCostCapNotice renders the user-facing cap message. Posted exactly
// once per thread; subsequent mentions are dropped silently. Numbers are
// included so the operator can quickly compare against config and decide
// whether to lift the cap or close the thread.
func FormatCostCapNotice(c CostCap, state QuotaState) string {
	in := c.InputTokens
	out := c.OutputTokens
	if in == 0 {
		in = DefaultBotTokenCapInput
	}
	if out == 0 {
		out = DefaultBotTokenCapOutput
	}
	return fmt.Sprintf(
		"⚠️ このスレッドの累積トークンが上限に達したため、これ以上の応答を停止します。\n"+
			"- 入力: %d / %d tokens\n"+
			"- 出力: %d / %d tokens\n"+
			"続ける場合は新しい issue/PR を立てるか、運用者へ上限引き上げを依頼してください。",
		state.TotalInputTokens, in,
		state.TotalOutputTokens, out,
	)
}
