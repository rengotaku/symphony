// Package sessionlimit provides shared helpers for detecting Claude session
// limit / context-length limit responses. Both the runner and pool packages
// import this package to avoid duplicating the detection patterns.
package sessionlimit

import (
	"encoding/json"
	"strings"
)

// IsResultSessionLimit reports whether raw (a Claude JSON result event) indicates
// the session hit its context-length or turn limit. It handles two cases:
//
//   - is_error=true: subtype="error_max_turns" (primary signal) or result text
//     containing "session" and a limit keyword (fallback, see #457).
//   - is_error=false: result text matched via IsTextSessionLimit (assistant
//     delivered the limit notification as a plain text message, see #515).
//
// api_error_status != 0 responses (401, 403, 5xx) are always excluded because
// those are HTTP-level errors handled separately.
func IsResultSessionLimit(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var env struct {
		IsError        bool   `json:"is_error"`
		Subtype        string `json:"subtype"`
		Result         string `json:"result"`
		APIErrorStatus int    `json:"api_error_status"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	if env.IsError {
		if env.APIErrorStatus != 0 {
			return false
		}
		if env.Subtype == "error_max_turns" {
			return true
		}
		// Fallback text matching for is_error=true (existing behaviour from #457):
		// error message text contains "session" and a limit keyword.
		lower := strings.ToLower(env.Result)
		return strings.Contains(lower, "session") &&
			(strings.Contains(lower, "maximum") || strings.Contains(lower, "limit") || strings.Contains(lower, "length"))
	}
	// is_error=false: check the result text for a text-only session limit message.
	return IsTextSessionLimit(env.Result)
}

// IsTextSessionLimit reports whether text (plain assistant text, such as
// accumulated assistant event content) looks like a session/context-length
// limit notification from Claude.
//
// Uses compound phrase matching to avoid false positives — single terms like
// "limit" or "session" in isolation do not match. The required patterns are
// deliberately stricter than the is_error=true fallback to handle arbitrary
// assistant text without misclassifying normal responses.
func IsTextSessionLimit(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)

	// English compound patterns ordered by specificity.
	// Each pattern requires at least two distinct terms to reduce false positives.
	switch {
	case strings.Contains(lower, "context window") &&
		containsAny(lower, "full", "limit", "maximum", "reached", "exceeded"):
		return true
	case strings.Contains(lower, "context length") &&
		containsAny(lower, "maximum", "limit", "reached", "exceeded"):
		return true
	case strings.Contains(lower, "maximum context"):
		// Phrase like "maximum context length" is highly specific.
		return true
	case strings.Contains(lower, "context limit"):
		// Phrase "context limit" is specific enough as a compound.
		return true
	case strings.Contains(lower, "session limit") &&
		containsAny(lower, "reached", "exceeded"):
		// "session limit reached/exceeded" — requires both parts so that
		// "I will not exceed the session limit" is NOT matched.
		return true
	case strings.Contains(lower, "session") &&
		strings.Contains(lower, "maximum") &&
		strings.Contains(lower, "length"):
		// Triple compound: "session maximum length" etc.
		return true
	}

	// Japanese compound patterns.
	// Use the original text (not lower) since ToLower does not affect CJK.
	if strings.Contains(text, "コンテキスト") &&
		containsAny(text, "上限", "いっぱい") {
		return true
	}
	if strings.Contains(text, "セッション") && strings.Contains(text, "上限") {
		return true
	}
	return false
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
