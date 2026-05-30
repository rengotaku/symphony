package runner

import "symphony/internal/config"

const (
	claudeModelOpus   = "claude-opus-4-7"
	claudeModelSonnet = "claude-sonnet-4-6"
)

// ResolveModel maps a parsed `:<alias>` suffix from the bot mention to the
// concrete `--model` value to pass `claude -p`.
func ResolveModel(cfg *config.Config, alias string) string {
	if alias == "" {
		alias = "sonnet"
	}
	if cfg != nil {
		if models := cfg.GetStringMap("bot.models"); models != nil {
			if v, ok := models[alias]; ok && v != "" {
				return v
			}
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
func ResolvePoolPhaseModel(cfg *config.Config, phaseAlias string) string {
	if cfg != nil {
		switch phaseAlias {
		case "qa":
			if v := cfg.GetString("bot.model_qa"); v != "" {
				return v
			}
		case "review":
			if v := cfg.GetString("bot.model_review"); v != "" {
				return v
			}
		}
	}
	return claudeModelOpus
}
