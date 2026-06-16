package contextdoc

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Summary holds the structured content produced by claude --resume for a
// closed sub-issue. Fields map to the specific _index.md sections they fill.
type Summary struct {
	Status        string `json:"status"`
	Goal          string `json:"goal"`
	AdoptedDesign string `json:"adopted_design"`
}

// summaryPrompt is sent to claude --resume to elicit a structured JSON summary
// of the work done in the closed issue. Plain JSON output is requested
// explicitly so parsing is unambiguous.
const summaryPrompt = `このissueでの作業を振り返り、以下をJSON形式のみで出力してください（Markdown記法やJSON以外の説明文は不要です）:
{"status":"完了した作業の一文要約","goal":"達成した目標（2〜3文）","adopted_design":"採用した設計・実装方針（箇条書き可）"}`

// SummarizeWithClaude runs claude --print --resume <sessionID> to produce a
// structured summary of the closed issue. Uses a 3-minute timeout.
//
// worktreePath is the host filesystem path of the QA worktree for this issue.
// It is set as cmd.Dir so claude resolves the session JSONL from
// ~/.claude/projects/<worktree-encoded>/<sessionID>.jsonl rather than from
// the daemon's own CWD. Pass "" to skip setting Dir (falls back to CWD).
//
// Returns an error if claude cannot be found, the session is missing, or
// the output cannot be parsed as JSON. The caller should gracefully fall back
// to static context-doc regeneration on error.
func SummarizeWithClaude(ctx context.Context, sessionID, worktreePath string) (Summary, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	// contextdoc always uses bypassPermissions: Issue context is not directly
	// available here, so --dangerously-skip-permissions is fixed (#624).
	cmd := exec.CommandContext(ctx, "claude", "--print", "--resume", sessionID, "--dangerously-skip-permissions", summaryPrompt)
	if worktreePath != "" {
		cmd.Dir = worktreePath
	}
	out, err := cmd.Output()
	if err != nil {
		return Summary{}, fmt.Errorf("claude --resume %s: %w", sessionID, err)
	}

	raw := strings.TrimSpace(string(out))
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end < 0 || end <= start {
		return Summary{}, fmt.Errorf("no JSON object in claude output (session=%s)", sessionID)
	}

	var s Summary
	if err := json.Unmarshal([]byte(raw[start:end+1]), &s); err != nil {
		return Summary{}, fmt.Errorf("unmarshal summary (session=%s): %w", sessionID, err)
	}
	return s, nil
}
