package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RepoCursor is the per-repository diff-poll cursor for the issue-comments
// repo stream (#31). It captures everything required for a 304-aware
// conditional GET on /repos/{repo}/issues/comments and for monotonic
// dedup across multiple ticks.
//
// LastPolledAt is the wall-clock timestamp the bot used as the `since`
// query parameter on its previous request (NOT the response's max
// updated_at). On first poll for a repo the field is the zero value, and
// the caller treats that as "no diff baseline yet" and seeds it with
// time.Now() so historical comments don't flood the sink.
//
// LastSeenCommentID is the maximum comment ID emitted in any prior tick.
// Per parent #12, GitHub's `since` is rounded down to the second so a
// previously-seen comment can re-appear in subsequent 200 responses; the
// `> last_seen` guard in ExtractMentions guarantees no duplicate dispatch.
type RepoCursor struct {
	Repo              string
	LastPolledAt      time.Time
	LastETag          string
	LastSeenCommentID int64
}

// RepoStore persists RepoCursor rows in the bot_repos SQLite table. Same
// shared-DB convention as ThreadStore: the metrics package owns the file
// lifecycle; this struct only owns row-level CRUD.
type RepoStore struct {
	db *sql.DB
}

// NewRepoStore wraps a shared *sql.DB. The bot_repos schema is created by
// the metrics package's migration so this constructor is intentionally
// trivial.
func NewRepoStore(db *sql.DB) *RepoStore {
	return &RepoStore{db: db}
}

// Get returns the persisted cursor for a repo. When the repo has never
// been polled before Get returns a zero-valued RepoCursor (with Repo
// populated) and ok=false so callers can distinguish "first poll" from
// "row found but cursor is zero".
func (s *RepoStore) Get(ctx context.Context, repo string) (RepoCursor, bool, error) {
	const q = `SELECT last_polled_at, last_etag, last_seen_comment_id
              FROM bot_repos WHERE repo = ?`
	var (
		c              = RepoCursor{Repo: repo}
		lastPolledText string
	)
	err := s.db.QueryRowContext(ctx, q, repo).Scan(&lastPolledText, &c.LastETag, &c.LastSeenCommentID)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("query bot_repos: %w", err)
	}
	t, perr := parseStoredTime(lastPolledText)
	if perr != nil {
		return c, true, fmt.Errorf("parse last_polled_at %q: %w", lastPolledText, perr)
	}
	c.LastPolledAt = t
	return c, true, nil
}

// Upsert writes the cursor for a repo, creating the row on first poll and
// touching updated_at on every subsequent write. created_at is preserved
// across upserts so audit trails show when symphony first noticed the repo.
func (s *RepoStore) Upsert(ctx context.Context, c RepoCursor) error {
	const q = `
INSERT INTO bot_repos (repo, last_polled_at, last_etag, last_seen_comment_id, created_at, updated_at)
VALUES (?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(repo) DO UPDATE SET
    last_polled_at = excluded.last_polled_at,
    last_etag = excluded.last_etag,
    last_seen_comment_id = excluded.last_seen_comment_id,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q,
		c.Repo,
		formatStoredTime(c.LastPolledAt),
		c.LastETag,
		c.LastSeenCommentID,
	); err != nil {
		return fmt.Errorf("upsert bot_repos: %w", err)
	}
	return nil
}
