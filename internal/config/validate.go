package config

import (
	"fmt"
	"sort"
	"strings"
)

// ValidateBotModelAliases checks that bot.models is non-empty and that each of
// the three phase aliases (bot.model_qa, bot.model_review, bot.model_impl)
// refers to a key present in bot.models. All validation errors are collected
// and returned together so the operator can fix all problems in one edit cycle.
//
// This must be called at daemon startup (fail-fast). Silent fallback at runtime
// is forbidden by design (D2 in parent #551).
func ValidateBotModelAliases(cfg *Config) error {
	models := cfg.GetStringMap("bot.models")
	if len(models) == 0 {
		return fmt.Errorf("bot.models must not be empty: it is the alias resolution table for bot.model_qa / bot.model_review / bot.model_impl")
	}

	phases := []struct {
		key   string
		alias string
	}{
		{"bot.model_qa", cfg.GetString("bot.model_qa")},
		{"bot.model_review", cfg.GetString("bot.model_review")},
		{"bot.model_impl", cfg.GetString("bot.model_impl")},
	}

	var errs []string
	for _, p := range phases {
		if p.alias == "" {
			errs = append(errs, fmt.Sprintf(
				"%s is empty; set it to an alias key defined in bot.models (e.g. %q)",
				p.key, firstKey(models),
			))
			continue
		}
		if _, ok := models[p.alias]; !ok {
			hint := ""
			if strings.HasPrefix(p.alias, "claude-") {
				hint = " (looks like a raw model ID — use an alias key instead, e.g. \"opus\")"
			}
			errs = append(errs, fmt.Sprintf(
				"%s=%q is not present in bot.models%s; valid aliases: %s",
				p.key, p.alias, hint, joinedKeys(models),
			))
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("bot model alias validation failed:\n  - %s", strings.Join(errs, "\n  - "))
}

// ValidateHeadroom checks the headroom proxy configuration (#628). It is a
// strict no-op when headroom.enabled=false: a disabled headroom must never
// block daemon startup regardless of the other keys' values (opt-in principle).
//
// When enabled, all problems are collected and returned together so the
// operator can fix them in one edit cycle:
//   - headroom.bin must be non-empty (symphony has no default; the proxy is
//     operator-installed and the launch command is operator-specific).
//   - headroom.port must be in the valid TCP range 1..65535.
//   - headroom.mode must be "token" or "cache".
//
// It takes the resolved HeadroomConfig (not *Config) so callers validate the
// exact value they will act on, with no hidden re-read of global config.
func ValidateHeadroom(hr HeadroomConfig) error {
	if !hr.Enabled {
		return nil
	}

	var errs []string
	if strings.TrimSpace(hr.Bin) == "" {
		errs = append(errs, "headroom.bin is empty; set it to the operator-installed headroom launch command (e.g. \"~/headroom-poc/venv/bin/headroom proxy --port 8787\")")
	}
	if hr.Port < 1 || hr.Port > 65535 {
		errs = append(errs, fmt.Sprintf("headroom.port=%d is out of range; use a TCP port between 1 and 65535", hr.Port))
	}
	if hr.Mode != "token" && hr.Mode != "cache" {
		errs = append(errs, fmt.Sprintf("headroom.mode=%q is invalid; use \"token\" or \"cache\"", hr.Mode))
	}

	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("headroom config validation failed:\n  - %s", strings.Join(errs, "\n  - "))
}

// joinedKeys returns the sorted, quoted keys of m as a comma-separated string.
func joinedKeys(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = fmt.Sprintf("%q", k)
	}
	return strings.Join(quoted, ", ")
}

// firstKey returns the alphabetically first key of m, or "" if m is empty.
func firstKey(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	return keys[0]
}
