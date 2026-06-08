package bot

import (
	"context"
	"log/slog"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// startupReaperItemFetcher is satisfied by *projects.Client.
type startupReaperItemFetcher interface {
	FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]projects.Item, error)
}

// startupReaperStatusUpdater is satisfied by *projects.Client.
type startupReaperStatusUpdater interface {
	UpdateStatus(ctx context.Context, projectID, itemID, fieldID, optionID string) error
}

// StartupReaper performs a one-shot scan at daemon startup and transitions
// stale "In progress" project items to Failed.
//
// All per-item errors are logged and do not prevent the daemon's normal
// polling loop from starting. The reaper never touches worktrees, branches,
// or runner-pool entries — those are intentionally left for post-mortem debugging.
type StartupReaper struct {
	fetcher   startupReaperItemFetcher
	updater   startupReaperStatusUpdater
	poster    CommentPoster
	projectID string
	fieldID   string
}

// NewStartupReaper wires the reaper with its dependencies.
func NewStartupReaper(
	fetcher startupReaperItemFetcher,
	updater startupReaperStatusUpdater,
	poster CommentPoster,
	projectID, fieldID string,
) *StartupReaper {
	return &StartupReaper{
		fetcher:   fetcher,
		updater:   updater,
		poster:    poster,
		projectID: projectID,
		fieldID:   fieldID,
	}
}

// reaperCrashComment is posted to each issue the reaper transitions to Failed.
// It provides daemon-crash context per parent issue #613.
const reaperCrashComment = "daemon が予期せず終了（クラッシュ）したため、この issue は自動的に Failed に遷移しました。" +
	"再実行するには issue のステータスを Ready に変更してください。"

// Run performs the one-shot startup scan. It never returns a non-nil error —
// all failures are logged so the daemon continues to its polling loop regardless.
func (r *StartupReaper) Run(ctx context.Context) {
	items, err := r.fetcher.FetchItems(ctx, r.projectID, config.StatusInProgress)
	if err != nil {
		slog.WarnContext(ctx, "startup reaper: fetch In progress items failed (non-fatal)", "err", err)
		return
	}
	if len(items) == 0 {
		slog.InfoContext(ctx, "startup reaper: no stale In progress issues found")
		return
	}
	slog.InfoContext(ctx, "startup reaper: stale In progress issues found", "count", len(items))
	for i := range items {
		r.transitionOneFailed(ctx, &items[i])
	}
}

func (r *StartupReaper) transitionOneFailed(ctx context.Context, item *projects.Item) {
	thread := ThreadKey{NameWithOwner: item.NameWithOwner, Number: item.Number}
	logArgs := []any{"thread", thread.String(), "item_id", item.ID}

	// 1. Transition status → Failed. Error is logged but processing continues.
	if err := r.updater.UpdateStatus(ctx, r.projectID, item.ID, r.fieldID, config.StatusFailed); err != nil {
		slog.WarnContext(ctx, "startup reaper: UpdateStatus failed", append(logArgs, "err", err)...)
	} else {
		slog.InfoContext(ctx, "startup reaper: transitioned to Failed", logArgs...)
	}

	// 2. Post retry guidance comment — exactly 1 per issue.
	if postErr := r.poster.Post(ctx, thread, reaperCrashComment); postErr != nil {
		slog.WarnContext(ctx, "startup reaper: post comment failed", append(logArgs, "err", postErr)...)
	}
}
