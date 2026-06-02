package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"symphony/internal/projects"
)

// issueCommenter posts comments to GitHub Issues via REST.
// It uses the same authTransport pattern as projects.Client.
type issueCommenter struct {
	client    *http.Client
	sessionID string
}

func newIssueCommenter(token string, sink projects.RateLimitSink, sessionID string) *issueCommenter {
	var transport http.RoundTripper = &bearerTransport{token: token, base: http.DefaultTransport}
	if sink != nil {
		transport = &projects.RateLimitCapturingTransport{Base: transport, Sink: sink}
	}
	return &issueCommenter{
		client:    &http.Client{Transport: transport},
		sessionID: sessionID,
	}
}

// leakPathPattern matches host paths that must never appear in a public
// GitHub comment (operator home dir, local workspace, ssh artifacts).
var leakPathPattern = regexp.MustCompile(`(?i)/home/[^/\s]+|Workspace/|\.ssh/`)

// leakAssignPattern matches `VAR_TOKEN=value` / `VAR_PAT: value` etc. where
// the value looks like a real secret (12+ chars of base64/hex-ish content).
// Bare env var names ("GH_TOKEN is required") and shell refs
// ("GH_TOKEN=$VAR" — `$` is not in the value char class) pass — #269.
var leakAssignPattern = regexp.MustCompile(`[A-Z][A-Z_]*_(?:TOKEN|PAT|SECRET|KEY)\s*[:=]\s*['"]?[A-Za-z0-9_\-]{12,}`)

// leakSecretPattern matches known secret prefixes regardless of context:
// GitHub tokens (ghp_/ghs_/gho_/ghu_/ghr_/github_pat_), OpenAI/Anthropic
// keys (sk-<provider>_…), and AWS access keys (AKIA/ASIA). 16+ chars after
// the prefix avoids matching docstring placeholders like "ghp_..." — #269.
var leakSecretPattern = regexp.MustCompile(`\b(?:ghp_|ghs_|gho_|ghu_|ghr_|github_pat_|sk-[a-zA-Z]+_|AKIA|ASIA)[A-Za-z0-9_\-]{16,}`)

// assertNoLeak returns an error if body contains patterns that would leak
// local environment details into a public GitHub comment.
func assertNoLeak(body string) error {
	for _, p := range []*regexp.Regexp{leakPathPattern, leakAssignPattern, leakSecretPattern} {
		if loc := p.FindString(body); loc != "" {
			slog.Error("comment leak guard tripped", "match", loc)
			return fmt.Errorf("comment leak guard: %q matched", loc)
		}
	}
	return nil
}

// postComment posts body as a new comment on the given issue.
func (c *issueCommenter) postComment(ctx context.Context, owner, repo string, issueNumber int, body string) error {
	body = AppendSessionFooter(body, c.sessionID)
	if err := assertNoLeak(body); err != nil {
		return err
	}

	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/comments", owner, repo, issueNumber)

	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return fmt.Errorf("marshal comment: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("post comment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("post comment: HTTP %d", resp.StatusCode)
	}
	return nil
}

// FormatReplyTo prepends a reply-to blockquote header to body when replyToURL is non-empty.
// The header follows the GitHub blockquote convention used by Symphony daemon replies:
//
//	> 返信先: <URL>
//
//	<original body>
//
// Returns body unchanged when replyToURL is empty so callers can pass the URL
// unconditionally without checking whether it is set.
func FormatReplyTo(body, replyToURL string) string {
	if replyToURL == "" {
		return body
	}
	return "> 返信先: " + replyToURL + "\n\n" + body
}

// formatStartComment assembles the comment body posted when Symphony begins processing an item.
func formatStartComment(branchName string) string {
	return fmt.Sprintf("## Symphony 起動\n\n- branch: `%s`", branchName)
}

// formatFailureComment assembles the comment body for a failed run (DL10).
// modifiedFiles is the git diff --stat count at the time of failure (0 = no code changes).
// attempt is 1-based; the N/M attempt line appears only when attempt >= 2.
// rateLimitResetAt is the Unix timestamp of the rate limit reset (0 if unavailable).
func formatFailureComment(exitCode int, cause killCause, rateLimitWaits []rateLimitWait, modifiedFiles, attempt, maxAttempts int, rateLimitResetAt int64) string {
	causeStr := string(cause)
	if causeStr == "" {
		causeStr = string(killCauseRuntime)
	}
	body := fmt.Sprintf("## Symphony runner failed\n\n- Exit code: `%d`\n- Cause: `%s`\n- Files modified: `%d`",
		exitCode, causeStr, modifiedFiles)
	if attempt >= 2 {
		if maxAttempts > 0 {
			body += fmt.Sprintf("\n- Attempt: `%d/%d`", attempt, maxAttempts)
		} else {
			body += fmt.Sprintf("\n- Attempt: `%d`", attempt)
		}
	}
	if section := formatRateLimitSection(rateLimitWaits); section != "" {
		body += "\n\n" + section
	}
	if guidance := formatRetryGuidance(string(cause), attempt, maxAttempts, rateLimitResetAt); guidance != "" {
		body += "\n\n---\n\n" + guidance
	}
	return body
}

// formatRateLimitSection renders one or two markdown sections depending on the
// status of each event:
//   - status == "rejected": API is actually blocked → "### Rate Limit 待機"
//     section with "(待機 N 秒)" annotation.
//   - other (allowed / allowed_warning / unknown / empty): API is passing through,
//     the event is informational → "### Rate Limit 通知" section with status= and
//     reset-time annotation, no "待機" wording.
//
// When both kinds are present, both sections are rendered (待機 first).
// Returns "" for nil/empty input.
func formatRateLimitSection(waits []rateLimitWait) string {
	if len(waits) == 0 {
		return ""
	}
	var rejected, notifications []rateLimitWait
	for _, w := range waits {
		if w.Status == "rejected" {
			rejected = append(rejected, w)
		} else {
			notifications = append(notifications, w)
		}
	}
	var sb strings.Builder
	if len(rejected) > 0 {
		sb.WriteString("### Rate Limit 待機\n\n")
		for _, w := range rejected {
			fmt.Fprintf(&sb, "- `%s` 検出 %s / リセット %s (待機 %d 秒)\n",
				w.RateLimitType,
				w.DetectedAt.Format("15:04:05"),
				w.ResetsAt.Format("15:04:05"),
				w.WaitSec,
			)
		}
	}
	if len(notifications) > 0 {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("### Rate Limit 通知\n\n")
		sb.WriteString("API は通過中の情報通知です（ブロックではありません）。\n\n")
		for _, w := range notifications {
			status := w.Status
			if status == "" {
				status = "(unset)"
			}
			fmt.Fprintf(&sb, "- `%s` 検出 %s status=%s (リセット %s)\n",
				w.RateLimitType,
				w.DetectedAt.Format("15:04:05"),
				status,
				w.ResetsAt.Format("15:04:05"),
			)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// formatPreClaudeFailureComment assembles the comment body for a failure that occurred
// before claude was started. summary is a short human-readable description of the stage failure.
func formatPreClaudeFailureComment(stage, summary string) string {
	timestamp := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	return fmt.Sprintf("## ⚠ Symphony 起動前失敗\n\nclaude 実行に到達せず終了しました。\n\n- ステップ: `%s`\n- 時刻: `%s`\n- 概要: `%s`",
		stage, timestamp, summary)
}

// stageToSummary maps a pre-claude stage name to a safe one-line summary suitable
// for inclusion in a public GitHub comment.
func stageToSummary(stage string) string {
	switch stage {
	case "worktree_ensure_clone":
		return "main worktree の clone に失敗しました (リポジトリ URL / 認証情報を確認してください)"
	case "worktree":
		return "worktree 作成に失敗しました"
	case "worktree_qa_dirty":
		return "QA worktree に未コミット変更が残っています (`/retry force` で archive 可能)"
	case "context_fetch":
		return "Issue コンテキスト取得に失敗しました"
	case "tasks_marker_missing":
		return "🚀 reaction なしで Ready に遷移したため Backlog に戻しました"
	case "empty_issue_body":
		return "Issue 本文が空のため実装をスキップしました（🚀 fast path）"
	case "self_declare_failed":
		return "🚀 fast path の Tasks 自己宣言フェーズでエラーが発生しました"
	case "prompt_render":
		return "prompt のレンダリングに失敗しました"
	case "proxy":
		return "proxy の起動に失敗しました"
	case "setup_log_dir":
		return "ログディレクトリ作成に失敗しました"
	case "oauth_refresh":
		return "Claude Code OAuth トークンの事前リフレッシュに失敗しました"
	case "classify":
		return "Issue タイトルの prefix が認識されません（feat/fix/docs を想定）"
	case "sandbox_pat_scope_insufficient":
		return "sandbox Bot PAT に contents:write (push) 権限がありません。PAT の設定を確認してください"
	default:
		return stage + " で失敗しました"
	}
}

// formatPreClaudeFailureCommentWithGuidance appends cause-based retry guidance to the
// pre-claude failure comment. It calls formatPreClaudeFailureComment for the base body
// and then appends the relevant guidance section.
func formatPreClaudeFailureCommentWithGuidance(stage, summary string, attempt, maxAttempts int) string {
	body := formatPreClaudeFailureComment(stage, summary)
	if guidance := formatRetryGuidance(stage, attempt, maxAttempts, 0); guidance != "" {
		body += "\n\n---\n\n" + guidance
	}
	return body
}

// formatWarningComment assembles a non-fatal warning comment body posted when the PR
// is missing a Closes #N closing issue reference.
func formatWarningComment(prURL, message string) string {
	return fmt.Sprintf("## Symphony 警告\n\n**PR:** %s\n\n%s", prURL, message)
}

// formatLinkReportComment assembles the report comment body posted after the
// runner successfully auto-links a PR back to its source issue by appending
// `Closes #N` to the PR body.
func formatLinkReportComment(prURL string, issueNumber int) string {
	return fmt.Sprintf(
		"## Symphony 自動リンク\n\n"+
			"**PR:** %s\n\n"+
			"`closingIssuesReferences` が空だったため、本 Issue `#%d` を closing issue として自動でリンクしました。"+
			"PR がマージされると本 Issue も自動 close されます。\n\n"+
			"（PR body 末尾に `Closes #%d` を追記しました）",
		prURL, issueNumber, issueNumber,
	)
}

// formatDirtyQAWorktreeComment assembles the informational comment posted when
// one or more QA worktrees have uncommitted changes at impl-phase start (#335).
// The impl run is not blocked (AddIssueWorktree always uses a fresh path), but
// the user is notified so they can inspect or commit the dirty contents.
func formatDirtyQAWorktreeComment(dirtyPaths []string) string {
	var lines string
	for _, p := range dirtyPaths {
		lines += fmt.Sprintf("- `%s`\n", p)
	}
	return "⚠️ QA worktree にコミットされていない変更が残っています（アーカイブをスキップして impl を続行します）:\n\n" +
		lines +
		"\n変更を保持したい場合は当該 worktree で `git add / git commit` を行ってください。" +
		"impl とは別の worktree のため、今回の実装には影響しません。"
}

// bearerTransport injects the Authorization: bearer header.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "bearer "+t.token)
	return t.base.RoundTrip(clone)
}
