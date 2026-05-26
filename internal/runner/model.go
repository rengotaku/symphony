package runner

import "symphony/internal/config"

// Built-in fallbacks for the two model aliases the bot understands. These
// strings are the `--model` argument values `claude -p` accepts. They must
// stay in sync with config.DefaultBotModels — the resolver uses them ONLY
// when neither the supplied cfg nor its BotModels map carries the alias
// (defensive against tests that construct a bare *config.Config without
// running config.Load).
const (
	claudeModelOpus   = "claude-opus-4-7"
	claudeModelSonnet = "claude-sonnet-4-6"
)

// ResolveModel maps a parsed `:<alias>` suffix from the bot mention to the
// concrete `--model` value to pass `claude -p`. The lookup order is:
//
//  1. `cfg.BotModels[alias]` — the user's TOML override or the default
//     installed by config.Load.
//  2. The package-level fallback (claudeModelOpus / claudeModelSonnet) for
//     the two well-known aliases. This catches the case where a test
//     constructs *config.Config{} by hand and never populates BotModels.
//  3. claudeModelSonnet as a final safety net.
//
// alias=="" means "no `:<suffix>` was supplied on the mention" — the
// runner falls back to the configured Sonnet entry so the existing default
// behavior (symphony has always run on Sonnet) is preserved.
//
// #55 requires propagation to stay unidirectional: ResolveModel does not
// rewrite the bot's user-visible state (MentionEvent.ModelAlias is what we
// log), it just translates one alias into the CLI flag value at the last
// possible moment. cfg may be nil only in tests; that path returns the
// built-in fallback as well.
func ResolveModel(cfg *config.Config, alias string) string {
	if alias == "" {
		alias = "sonnet"
	}
	if cfg != nil {
		if v, ok := cfg.BotModels[alias]; ok && v != "" {
			return v
		}
	}
	switch alias {
	case "opus":
		return claudeModelOpus
	case "sonnet":
		return claudeModelSonnet
	}
	return claudeModelSonnet
}

// ResolvePoolPhaseModel returns the Claude model ID for the given pool phase.
// phaseAlias must be pool.Phase.String() — "qa" or "review". It reads the
// per-phase default from cfg (set via SYMPHONY_MODEL_QA / SYMPHONY_MODEL_REVIEW
// or the equivalent TOML keys), falling back to claudeModelOpus when cfg is nil
// or the field is empty. Both pool phases default to opus (#364 Decision Log).
func ResolvePoolPhaseModel(cfg *config.Config, phaseAlias string) string {
	if cfg != nil {
		switch phaseAlias {
		case "qa":
			if cfg.ModelQA != "" {
				return cfg.ModelQA
			}
		case "review":
			if cfg.ModelReview != "" {
				return cfg.ModelReview
			}
		}
	}
	return claudeModelOpus
}
