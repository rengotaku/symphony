package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/runner"
)

// silentDropNoticeThrottle is the per-thread cooldown for silent-drop
// notices. Same 24h window as the unrecognized-mention hint (#195) so that
// authors who repeatedly post into a closed/scope-missing thread are not
// spammed with the same explanation.
const silentDropNoticeThrottle = 24 * time.Hour

// SilentDropReason identifies which silent-drop site triggered the notice.
// The value drives the body template so the message tells the author *why*
// the bot did not act and what to do to recover.
type SilentDropReason string

const (
	// SilentDropReasonScopeMissingIssue — the Issue comment's parent project
	// item is not currently in scope (Backlog / In Review / Failed / Ready /
	// FirstThing / Tasks / Discussion / CommandBoard). Recovery: move the
	// Issue back into one of those statuses and repost.
	SilentDropReasonScopeMissingIssue SilentDropReason = "scope_missing"
	// SilentDropReasonScopeMissingPR — a PR comment whose parent Issue is
	// not in scope (e.g. the parent Issue was just CLOSED, #481 root case).
	// Recovery: reopen the parent Issue and repost.
	SilentDropReasonScopeMissingPR SilentDropReason = "scope_missing_pr"
	// SilentDropReasonExternalPRParentUnknown — a PR comment whose parent
	// Issue could not be resolved (external PR / no `feat/issue-<N>-...`
	// branch / no closingIssuesReferences). Recovery: rename the branch or
	// link the parent Issue via a closing keyword.
	SilentDropReasonExternalPRParentUnknown SilentDropReason = "external_pr_parent_unknown"
)

// silentDropNoticeBodies maps each reason to its user-facing explanation. The
// bodies are written in Japanese to match the rest of the bot's UX (#195
// hint, /clarify, dispatch error messages, etc).
var silentDropNoticeBodies = map[SilentDropReason]string{
	SilentDropReasonScopeMissingIssue: `@%s メンションは受け取りましたが、この Issue は現在の作業 scope（Backlog / In Review / Failed / Ready / FirstThing / Tasks / Discussion / CommandBoard）に含まれていないため対応しません。

Issue を該当ステータスに戻してから再度メンションしてください。`,
	SilentDropReasonScopeMissingPR: `@%s メンションは受け取りましたが、この PR の親 Issue が現在の作業 scope（Backlog / In Review / Failed / Ready / FirstThing / Tasks / Discussion / CommandBoard）に含まれていないため対応しません。

親 Issue を Open かつ該当ステータスに戻してから再度メンションしてください。`,
	SilentDropReasonExternalPRParentUnknown: `@%s メンションは受け取りましたが、この PR に紐づく親 Issue を解決できなかったため対応しません。

ブランチ名を ` + "`feat/issue-<番号>-...`" + ` 形式にするか、PR 本文の closing keyword（` + "`Closes #<番号>`" + ` 等）で親 Issue を紐付けてください。`,
}

// SilentDropNoticeStore is the subset of *ThreadStore needed by the silent-
// drop notice throttle. Production wires *ThreadStore; tests inject a fake.
type SilentDropNoticeStore interface {
	GetLastSilentDropNoticeAt(ctx context.Context, key ThreadKey) (time.Time, bool, error)
	SetLastSilentDropNoticeAt(ctx context.Context, key ThreadKey, at time.Time) error
}

// MaybePostSilentDropNotice posts a silent-drop explanation comment to the
// thread when the per-thread throttle allows. Returns (true, nil) when the
// notice was posted, (false, nil) when throttled or the reason has no
// template, and (false, err) on store/post failure.
//
// replyToURL is the HTML URL of the comment that triggered the silent drop;
// when non-empty it is prepended as a reply-to blockquote header so the
// author can trace which of their messages was dropped.
//
// SetLastSilentDropNoticeAt failure after a successful Post is logged as
// WARN but not propagated — the user-visible notice already landed; an
// earlier throttle reset is preferable to surfacing a transient DB write
// error as if the post itself had failed.
func MaybePostSilentDropNotice(
	ctx context.Context,
	store SilentDropNoticeStore,
	poster CommentPoster,
	thread ThreadKey,
	reason SilentDropReason,
	authorLogin string,
	now time.Time,
	replyToURL string,
) (bool, error) {
	template, ok := silentDropNoticeBodies[reason]
	if !ok {
		return false, nil
	}
	last, _, err := store.GetLastSilentDropNoticeAt(ctx, thread)
	if err != nil {
		return false, fmt.Errorf("silent-drop notice GetLastSilentDropNoticeAt %s: %w", thread.String(), err)
	}
	if !last.IsZero() && now.Sub(last) < silentDropNoticeThrottle {
		return false, nil
	}
	body := runner.FormatReplyTo(fmt.Sprintf(template, authorLogin), replyToURL)
	if err := poster.Post(ctx, thread, body); err != nil {
		return false, fmt.Errorf("silent-drop notice post %s: %w", thread.String(), err)
	}
	if err := store.SetLastSilentDropNoticeAt(ctx, thread, now); err != nil {
		slog.WarnContext(ctx, "silent-drop notice SetLastSilentDropNoticeAt failed (non-fatal)",
			"thread", thread.String(), "error", err)
	}
	return true, nil
}
