package runner

import (
	"fmt"

	"symphony/internal/config"
)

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

// ResolvePoolPhaseModel returns the Claude model ID for the given pool phase
// by reading the alias from bot.model_{phase} and resolving it through bot.models.
// Returns an error when the alias is absent from bot.models — callers must not
// silently fall back to a hard-coded model ID.
func ResolvePoolPhaseModel(cfg *config.Config, phase string) (string, error) {
	var alias string
	if cfg != nil {
		switch phase {
		case "qa":
			alias = cfg.GetString("bot.model_qa")
		case "review":
			alias = cfg.GetString("bot.model_review")
		case "impl":
			alias = cfg.GetString("bot.model_impl")
		}
	}
	if alias == "" {
		return "", fmt.Errorf("bot.model_%s is not set", phase)
	}
	if cfg != nil {
		if models := cfg.GetStringMap("bot.models"); models != nil {
			if id, ok := models[alias]; ok && id != "" {
				return id, nil
			}
		}
	}
	return "", fmt.Errorf("bot.model_%s=%q is not present in bot.models", phase, alias)
}
