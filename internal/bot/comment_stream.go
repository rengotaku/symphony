package bot

import (
	"context"
	"log/slog"
	"time"
)

// cursorStream holds the shared cursor-management state for a single polling
// iteration of any comment-like stream. Create with newCursorStream; use
// HandleNotModified for the HTTP 304 fast path, UpdateMaxID to track the
// rolling maximum item ID, and Commit to build the upsert closure that
// callers return after tickWg.Wait().
type cursorStream struct {
	p         *Poller
	cursorKey string // the key passed to repos.Get / repos.Upsert
	logPrefix string // stream label used in log messages, e.g. "bot repos"
	repo      string // physical repo name — used only in slog attrs

	Cursor        RepoCursor // as returned by repos.Get
	Found         bool       // true when a cursor row already existed in the DB
	FirstPoll     bool       // true when no previous poll timestamp exists
	Since         time.Time  // start-of-window for since= filtering; equals pollStartedAt on first poll
	MaxID         int64      // rolling maximum comment/review ID; callers advance via UpdateMaxID
	pollStartedAt time.Time
}

// newCursorStream fetches the cursor for cursorKey and initialises a
// cursorStream ready for use. Returns nil on repos.Get failure (error already
// logged to slog).
//
// First-poll seeding: on the initial poll Since is set to pollStartedAt
// (time.Now) rather than the zero cursor timestamp. This avoids scanning
// unbounded history — the next window captures only comments created after
// this tick (Issue #31 / #18 constraint).
func newCursorStream(ctx context.Context, p *Poller, cursorKey, logPrefix, repo string) *cursorStream {
	cursor, found, err := p.repos.Get(ctx, cursorKey)
	if err != nil {
		slog.WarnContext(ctx, logPrefix+" repos get failed", "repo", repo, "error", err)
		return nil
	}
	pollStartedAt := time.Now().UTC()
	since := cursor.LastPolledAt
	firstPoll := since.IsZero()
	if firstPoll {
		since = pollStartedAt
	}
	return &cursorStream{
		p:             p,
		cursorKey:     cursorKey,
		logPrefix:     logPrefix,
		repo:          repo,
		Cursor:        cursor,
		Found:         found,
		FirstPoll:     firstPoll,
		Since:         since,
		MaxID:         cursor.LastSeenCommentID,
		pollStartedAt: pollStartedAt,
	}
}

// HandleNotModified handles the HTTP 304 (Not Modified) fast path. When
// notModified is true it immediately advances the cursor (preserving
// LastSeenCommentID), upserts it, and returns true — the caller must return
// nil. Returns false when there is new content to process.
func (cs *cursorStream) HandleNotModified(ctx context.Context, notModified bool, newETag string) bool {
	if !notModified {
		return false
	}
	c := RepoCursor{
		Repo:              cs.cursorKey,
		LastSeenCommentID: cs.Cursor.LastSeenCommentID,
		LastPolledAt:      cs.pollStartedAt,
		LastETag:          cs.Cursor.LastETag,
	}
	if newETag != "" {
		c.LastETag = newETag
	}
	if err := cs.p.repos.Upsert(ctx, c); err != nil {
		slog.WarnContext(ctx, cs.logPrefix+" repos upsert failed", "repo", cs.repo, "error", err)
	}
	return true
}

// UpdateMaxID advances the rolling maximum ID when id exceeds the current MaxID.
func (cs *cursorStream) UpdateMaxID(id int64) {
	if id > cs.MaxID {
		cs.MaxID = id
	}
}

// Commit builds a RepoCursor from watermark and newETag and returns a closure
// that upserts it. The closure is meant to be returned by the caller and
// executed by the tick goroutine after tickWg.Wait().
func (cs *cursorStream) Commit(ctx context.Context, watermark int64, newETag string) func() {
	newCursor := RepoCursor{
		Repo:              cs.cursorKey,
		LastSeenCommentID: watermark,
		LastPolledAt:      cs.pollStartedAt,
		LastETag:          cs.Cursor.LastETag,
	}
	if newETag != "" {
		newCursor.LastETag = newETag
	}
	logPrefix := cs.logPrefix
	repo := cs.repo
	return func() {
		if err := cs.p.repos.Upsert(ctx, newCursor); err != nil {
			slog.WarnContext(ctx, logPrefix+" repos upsert failed", "repo", repo, "error", err)
		}
	}
}
