package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/runner"
)

const hintThrottle = 24 * time.Hour

// hintBody is the hint comment template (#195). Alias is always @symphony
// in the message regardless of the configured alias so the hint reads
// naturally; production aliases are typically "symphony".
var hintBody = `@%s mention の文法を認識できませんでした。次のいずれかを試してください:
- ` + "`@symphony /tasks`" + ` (タスク分解)
- ` + "`@symphony /sync`" + `  (issue body 同期)
- ` + "`@symphony /codereset`" + ` (worktree クリーン)
- ` + "`@symphony /retry`" + ` (Failed → Ready リトライ)
- ` + "`@symphony`" + ` (Q&A、モデル alias は ` + "`:opus` `:sonnet` `:haiku`" + `)
- 引数は space-separated token (例: ` + "`/tasks force`" + `, ` + "`/sync approve all`" + `)。` + "`--`" + ` プレフィックスは使わない`

// HintStore is the subset of *ThreadStore needed by the hint throttle.
// Production wires *ThreadStore; tests inject a fake.
type HintStore interface {
	GetLastHintAt(ctx context.Context, key ThreadKey) (time.Time, bool, error)
	SetLastHintAt(ctx context.Context, key ThreadKey, at time.Time) error
}

// MaybePostHint posts a hint comment to the thread when the 24h per-issue
// throttle allows. Returns (true, nil) when the hint was posted, (false,
// nil) when throttled, and (false, err) on posting or store failure.
//
// replyToURL is the HTML URL of the mention comment that triggered the hint;
// when non-empty it is prepended as a reply-to blockquote header.
//
// SetLastHintAt failure after a successful Post is logged as WARN but is
// not returned as an error — the hint reached the user; the cursor miss
// just means the 24h window resets sooner than intended.
func MaybePostHint(ctx context.Context, store HintStore, poster CommentPoster, thread ThreadKey, authorLogin string, now time.Time, replyToURL string) (bool, error) {
	last, _, err := store.GetLastHintAt(ctx, thread)
	if err != nil {
		return false, fmt.Errorf("hint GetLastHintAt %s: %w", thread.String(), err)
	}
	if !last.IsZero() && now.Sub(last) < hintThrottle {
		return false, nil
	}
	body := runner.FormatReplyTo(fmt.Sprintf(hintBody, authorLogin), replyToURL)
	if err := poster.Post(ctx, thread, body); err != nil {
		return false, fmt.Errorf("hint post %s: %w", thread.String(), err)
	}
	if err := store.SetLastHintAt(ctx, thread, now); err != nil {
		slog.WarnContext(ctx, "hint SetLastHintAt failed (non-fatal)",
			"thread", thread.String(), "error", err)
	}
	return true, nil
}
