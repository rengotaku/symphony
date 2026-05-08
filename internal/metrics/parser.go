// Package metrics provides token usage recording and statistics for claude runs.
package metrics

import "encoding/json"

// ClaudeUsage holds token counts from `claude -p --output-format json`.
type ClaudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// TotalTokens returns the sum of all token types.
func (u ClaudeUsage) TotalTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
}

// claudeJSONResponse is the top-level shape of `claude -p --output-format json`.
type claudeJSONResponse struct {
	Usage ClaudeUsage `json:"usage"`
}

// ParseUsage extracts token usage from the full claude JSON response.
// Returns zero-value on error (best-effort).
func ParseUsage(raw []byte) ClaudeUsage {
	if len(raw) == 0 {
		return ClaudeUsage{}
	}
	var resp claudeJSONResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return ClaudeUsage{}
	}
	return resp.Usage
}
