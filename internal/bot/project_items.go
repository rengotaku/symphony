package bot

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ProjectItemStore persists the latest known Project v2 items into the
// bot_project_items SQLite table introduced by #316. The table is the
// single source of truth for downstream goroutines (FirstThing /
// BacklogRocket / ReadyRocket / ReadyFlip / comment polling) so a
// transient FetchItems (GraphQL) failure no longer freezes Dispatch.
//
// Schema lives in internal/metrics. This struct only owns row-level CRUD,
// matching the convention used by RepoStore / ThreadStore.
type ProjectItemStore struct {
	db *sql.DB
}

// NewProjectItemStore wraps a shared *sql.DB. The bot_project_items table
// is created by the metrics package's migration so this constructor is
// intentionally trivial.
func NewProjectItemStore(db *sql.DB) *ProjectItemStore {
	return &ProjectItemStore{db: db}
}

// Upsert writes the fetched items into bot_project_items. Items already
// present are updated (title / status / url may change between ticks);
// removed_at is cleared so a previously logically-deleted item that the
// GraphQL response brought back is re-activated for downstream goroutines.
//
// All rows are written in a single transaction so a concurrent
// SelectByStatus from another goroutine sees a coherent snapshot.
func (s *ProjectItemStore) Upsert(ctx context.Context, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const q = `
INSERT INTO bot_project_items
    (project_item_id, name_with_owner, number, url, title, status_option_id, fetched_at, removed_at)
VALUES
    (?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), '')
ON CONFLICT(project_item_id) DO UPDATE SET
    name_with_owner  = excluded.name_with_owner,
    number           = excluded.number,
    url              = excluded.url,
    title            = excluded.title,
    status_option_id = excluded.status_option_id,
    fetched_at       = excluded.fetched_at,
    removed_at       = ''`
	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return fmt.Errorf("prepare upsert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, it := range items {
		if it.ProjectItemID == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx,
			it.ProjectItemID,
			it.Thread.NameWithOwner,
			it.Thread.Number,
			it.URL,
			it.Title,
			it.StatusOptionID,
		); err != nil {
			return fmt.Errorf("exec upsert %s: %w", it.ProjectItemID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit upsert: %w", err)
	}
	return nil
}

// SelectByStatus returns all items whose status matches statusOptionID and
// have not been logically deleted (removed_at == ”). Returns an empty
// slice when nothing matches — never nil-on-success so callers can range
// without a nil guard.
func (s *ProjectItemStore) SelectByStatus(ctx context.Context, statusOptionID string) ([]Item, error) {
	if statusOptionID == "" {
		return []Item{}, nil
	}
	const q = `SELECT project_item_id, name_with_owner, number, url, title, status_option_id
              FROM bot_project_items
              WHERE status_option_id = ? AND removed_at = ''
              ORDER BY project_item_id`
	rows, err := s.db.QueryContext(ctx, q, statusOptionID)
	if err != nil {
		return nil, fmt.Errorf("query bot_project_items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(
			&it.ProjectItemID,
			&it.Thread.NameWithOwner,
			&it.Thread.Number,
			&it.URL,
			&it.Title,
			&it.StatusOptionID,
		); err != nil {
			return nil, fmt.Errorf("scan bot_project_items: %w", err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bot_project_items: %w", err)
	}
	return out, nil
}

// SelectByStatuses is the multi-status variant of SelectByStatus. Used by
// the comment-polling goroutine which needs every in-scope item to build
// its repo list. Empty statuses are skipped so callers can pass the same
// nonEmpty(...) filter the poller uses for FetchItems.
func (s *ProjectItemStore) SelectByStatuses(ctx context.Context, statusOptionIDs []string) ([]Item, error) {
	filtered := make([]string, 0, len(statusOptionIDs))
	for _, id := range statusOptionIDs {
		if id != "" {
			filtered = append(filtered, id)
		}
	}
	if len(filtered) == 0 {
		return []Item{}, nil
	}
	placeholders := strings.Repeat("?,", len(filtered))
	placeholders = placeholders[:len(placeholders)-1]
	q := `SELECT project_item_id, name_with_owner, number, url, title, status_option_id
              FROM bot_project_items
              WHERE status_option_id IN (` + placeholders + `) AND removed_at = ''
              ORDER BY project_item_id`
	args := make([]any, 0, len(filtered))
	for _, id := range filtered {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query bot_project_items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(
			&it.ProjectItemID,
			&it.Thread.NameWithOwner,
			&it.Thread.Number,
			&it.URL,
			&it.Title,
			&it.StatusOptionID,
		); err != nil {
			return nil, fmt.Errorf("scan bot_project_items: %w", err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bot_project_items: %w", err)
	}
	return out, nil
}

// MarkRemoved logically deletes any row whose project_item_id is NOT in
// presentIDs. presentIDs is the set of IDs returned by the most recent
// successful FetchItems response — anything missing is presumed
// closed/removed from the Project board.
//
// presentIDs may be empty: a Project that legitimately has zero in-scope
// items today should mark every existing row as removed. The caller is
// responsible for only invoking this method on a successful Poll;
// FetchItems errors must not trigger logical deletion (otherwise a
// GraphQL hiccup would zombie-flag everything).
func (s *ProjectItemStore) MarkRemoved(ctx context.Context, presentIDs []string) error {
	if len(presentIDs) == 0 {
		const q = `UPDATE bot_project_items
                   SET removed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
                   WHERE removed_at = ''`
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("mark all removed: %w", err)
		}
		return nil
	}
	placeholders := strings.Repeat("?,", len(presentIDs))
	placeholders = placeholders[:len(placeholders)-1]
	q := `UPDATE bot_project_items
              SET removed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
              WHERE removed_at = '' AND project_item_id NOT IN (` + placeholders + `)`
	args := make([]any, 0, len(presentIDs))
	for _, id := range presentIDs {
		args = append(args, id)
	}
	if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("mark removed: %w", err)
	}
	return nil
}
