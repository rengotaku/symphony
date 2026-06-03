package bot

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// ReadyFlipDispatcher dispatches a daemon run for items that have just entered
// Ready status.
type ReadyFlipDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// ReadyFlipStore is the DB interface ReadyFlipRunner needs for thread-level state.
type ReadyFlipStore interface {
	GetLastSeenStatus(ctx context.Context, key ThreadKey) (string, error)
	SetLastSeenStatus(ctx context.Context, key ThreadKey, status string) error
}

// ReadyFlipRunner implements ReadyFlipDispatcher.
// When an item enters Ready status it checks for an allowed 🚀 reaction on the
// issue. If found, the symphony poller's impl runner handles execution and this
// runner is a no-op. If no 🚀 reaction is found, it posts a guide comment.
type ReadyFlipRunner struct {
	cfg    *config.Config
	hc     *http.Client
	store  ReadyFlipStore
	poster CommentPoster
	events *EventRecorder
}

// NewReadyFlipRunner creates a ReadyFlipRunner.
func NewReadyFlipRunner(
	cfg *config.Config,
	store ReadyFlipStore,
	poster CommentPoster,
) *ReadyFlipRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &ReadyFlipRunner{
		cfg:    cfg,
		hc:     hc,
		store:  store,
		poster: poster,
	}
}

// WithEventRecorder attaches a bot_events recorder.
func (r *ReadyFlipRunner) WithEventRecorder(ev *EventRecorder) *ReadyFlipRunner {
	r.events = ev
	return r
}

// Dispatch implements ReadyFlipDispatcher.
func (r *ReadyFlipRunner) Dispatch(ctx context.Context, item Item) error {
	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("ready flip: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	lastSeen, err := r.store.GetLastSeenStatus(ctx, item.Thread)
	if err != nil {
		return fmt.Errorf("ready flip: get last seen status: %w", err)
	}

	// Re-entry guard: already dispatched for this Ready transition.
	if lastSeen == r.cfg.GetString("status_ready_id") {
		slog.InfoContext(ctx, "ready flip: already dispatched, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.ready_flip.skip")
		r.events.Record(ctx, item.Thread, "bot.ready_flip.skip", WithEventActor("system"))
		return nil
	}

	// Update last_seen_status to Ready immediately to prevent re-fire.
	if setErr := r.store.SetLastSeenStatus(ctx, item.Thread, r.cfg.GetString("status_ready_id")); setErr != nil {
		slog.WarnContext(ctx, "ready flip: set last seen status failed",
			"item", item.ProjectItemID, "error", setErr)
	}

	// Check for 🚀 authorization. If a 🚀 reaction is present, the
	// BacklogRocketRunner already handled the Backlog→Ready transition; defer
	// impl to the symphony poller (context_fetcher reads the body directly).
	allowed := resolveAllowedAuthors(r.cfg.GetStringSlice("bot.allowed_authors"), owner)
	reactions, reactErr := FetchIssueReactions(ctx, r.hc, owner, repo, item.Thread.Number)
	if reactErr != nil {
		slog.WarnContext(ctx, "ready flip: fetch reactions failed",
			"item", item.ProjectItemID, "error", reactErr)
	} else if HasAllowedRocketReaction(reactions, allowed) {
		slog.InfoContext(ctx, "ready flip: 🚀 reaction detected, deferring to symphony poller",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "event", "bot.ready_flip.skip_rocket")
		r.events.Record(ctx, item.Thread, "bot.ready_flip.skip_rocket", WithEventActor("system"))
		return nil
	}

	readySessionID := runner.HashSessionID(fmt.Sprintf("ready_flip:%s", item.Thread.String()))
	msg := runner.AppendSessionFooter("🚀 reaction が見つかりません。issue 本文に 🚀 reaction を付けてから **Backlog** → **Ready** の順で遷移してください。", readySessionID)
	if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
		slog.WarnContext(ctx, "ready flip: post warning failed", "item", item.ProjectItemID, "error", postErr)
	}
	return nil
}
