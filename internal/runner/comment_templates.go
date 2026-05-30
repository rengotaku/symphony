package runner

import (
	"fmt"
	"time"

	"symphony/internal/runner/retry"
)

const (
	// MentionRetry is the canonical mention command to request a retry.
	// Sub B (#119) confirmed that :<model> is required; modelless @symphony retry is rejected.
	MentionRetry = "@symphony:opus retry"
)

// formatSuccessComment builds the comment posted to the issue when a PR is
// successfully created. The attempt N/M suffix appears only when attempt >= 2
// so first-run noise is avoided (GitHub auto-link via Closes #N covers that case).
func formatSuccessComment(prURL string, attempt, maxAttempts int) string {
	base := fmt.Sprintf("✅ PR %s を作成しました", prURL)
	if attempt >= 2 {
		if maxAttempts > 0 {
			base += fmt.Sprintf(" (attempt %d/%d)", attempt, maxAttempts)
		} else {
			base += fmt.Sprintf(" (attempt %d)", attempt)
		}
	}
	return base
}

// formatRetryGuidance returns cause-specific guidance to append to failure comments.
// It uses retry.ClassifyCause to route to the correct class handler.
// Returns "" for an empty or unrecognised cause so callers can fall back
// to the pre-existing comment body without modification.
func formatRetryGuidance(cause string, attempt, maxAttempts int, rateLimitResetAt int64) string {
	if cause == "" {
		return ""
	}
	p := retry.ClassifyCause(cause)
	atCap := maxAttempts > 0 && attempt >= maxAttempts
	switch p.Class {
	case retry.PolicyClassAuto:
		return autoRetryGuidance(cause, rateLimitResetAt, atCap)
	case retry.PolicyClassMention:
		return mentionRetryGuidance(cause)
	default: // PolicyClassInfra and unknown
		return infraRetryGuidance(cause)
	}
}

func autoRetryGuidance(cause string, rateLimitResetAt int64, atCap bool) string {
	var base string
	switch cause {
	case "rate_limit_exceeded":
		resetStr := "不明"
		if rateLimitResetAt > 0 {
			resetStr = time.Unix(rateLimitResetAt, 0).Local().Format(time.RFC3339)
		}
		base = fmt.Sprintf("API rate limit 到達。reset: %s 以降に自動再走します。", resetStr)
	case "heartbeat_killed":
		base = "ストリームが停滞したため停止しました。自動で再走されます。"
	case "context_fetch":
		base = "Issue コンテキスト取得に失敗しました。自動で再走されます。"
	default:
		base = "自動で再走されます。"
	}
	if atCap {
		base += fmt.Sprintf("\n\n試行上限に到達済み。`%s` で手動再走してください。", MentionRetry)
	}
	return base
}

func mentionRetryGuidance(cause string) string {
	switch cause {
	case "no_pr_created":
		return fmt.Sprintf("Claude が PR を作成せずに完了しました。`%s` で再走できます。", MentionRetry)
	case "timeout":
		return fmt.Sprintf("タイムアウトで停止しました。`%s` で再走可能ですが、タスクが大きい場合は粒度を分けてください。", MentionRetry)
	case "worktree", "worktree_ensure_clone":
		return fmt.Sprintf("worktree セットアップ失敗。`%s` で再走できます。git-crypt 等の host 側準備をご確認ください。", MentionRetry)
	case "tasks_marker_missing":
		return "Tasks コメントがまだありません。\n\n" +
			"- Tasks を経て実装する場合: `@symphony:opus tasks` で Tasks を生成してから、status を `Ready` に戻してください。\n" +
			"- Tasks を使わず直接実装する場合: **Backlog** に戻して issue 本文に 🚀 reaction を付けてください（🚀 fast-path）。"
	case "empty_issue_body":
		return "🚀 fast path で起動しましたが Issue 本文が空です。本文に実装内容を記載してから、再度 🚀 を付与してください。"
	case "self_declare_failed":
		return "🚀 fast path の Tasks 自己宣言フェーズに失敗しました。issue 本文または Q&A コメントを確認のうえ、Status を Ready に戻して再走してください。"
	default:
		return fmt.Sprintf("`%s` で再走できます。", MentionRetry)
	}
}

func infraRetryGuidance(cause string) string {
	switch cause {
	case "worktree_qa_dirty":
		// #252: the dirty QA worktree blocks the impl tick. Repo owners
		// can clear it from GitHub via `/retry force` (archives the
		// worktree to _archives/<basename>_archive_dirty_qa_<ts> and flips back to Ready).
		return "QA worktree に未コミット変更が残っているため impl phase に進めません。`@symphony:opus /retry force` (repo owner のみ) で dirty worktree を `_archives/` 以下にアーカイブしたうえで自動的に再走できます。"
	case "runtime_error":
		return "実行環境エラー (人手介入推奨)。log 確認後、status を Ready に手動変更して再走してください。"
	case "prompt_render":
		return "prompt 構築でエラー (実装バグの可能性)。報告を推奨します。解決後、status を Ready に手動変更してください。"
	case "oauth_refresh":
		return "OAuth token refresh 失敗 (infra)。daemon log を確認のうえ、status を Ready に手動変更して再走してください。"
	case "install_token":
		return "GitHub App install token 取得失敗 (infra)。daemon log を確認のうえ、status を Ready に手動変更して再走してください。"
	case "proxy":
		return "proxy 起動失敗 (infra)。daemon log を確認のうえ、status を Ready に手動変更して再走してください。"
	case "setup_log_dir":
		return "ログディレクトリ作成失敗 (infra)。daemon log を確認のうえ、status を Ready に手動変更して再走してください。"
	case "sandbox_pat_scope_insufficient":
		return "sandbox Bot PAT の contents:write (push) 権限が不足しています。PAT に対象リポジトリへの push 権限を付与のうえ、status を Ready に手動変更して再走してください。"
	default:
		return "実行環境エラー (人手介入推奨)。原因確認後、status を Ready に手動変更してください。"
	}
}
