package bot

import (
	"context"

	"symphony/internal/runner"
)

// replyToPoster wraps a TasksCommentPoster and prepends a reply-to blockquote
// header ("> 返信先: <URL>") to every Post and PostGetID body when the URL is
// non-empty. Satisfies both CommentPoster and TasksCommentPoster.
type replyToPoster struct {
	inner      TasksCommentPoster
	replyToURL string
}

func (w *replyToPoster) Post(ctx context.Context, thread ThreadKey, body string) error {
	return w.inner.Post(ctx, thread, runner.FormatReplyTo(body, w.replyToURL))
}

func (w *replyToPoster) PostGetID(ctx context.Context, thread ThreadKey, body string) (int64, error) {
	return w.inner.PostGetID(ctx, thread, runner.FormatReplyTo(body, w.replyToURL))
}

// withReplyTo returns a TasksCommentPoster that prepends the reply-to header.
// When replyToURL is empty, inner is returned unchanged (no allocation).
func withReplyTo(inner TasksCommentPoster, replyToURL string) TasksCommentPoster {
	if replyToURL == "" {
		return inner
	}
	return &replyToPoster{inner: inner, replyToURL: replyToURL}
}
