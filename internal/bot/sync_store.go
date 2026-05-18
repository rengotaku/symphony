package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// SyncPoint represents one proposed update to a named section in the issue body.
type SyncPoint struct {
	Num        int
	Section    string
	NewContent string
}

// SyncStore persists pending sync proposals keyed by ThreadKey.
type SyncStore interface {
	GetSyncProposal(ctx context.Context, key ThreadKey) (proposalID string, commentID int64, points []SyncPoint, err error)
	SetSyncProposal(ctx context.Context, key ThreadKey, proposalID string, commentID int64, points []SyncPoint) error
	ClearSyncProposal(ctx context.Context, key ThreadKey) error
}

// SyncProposalStore wraps a shared *sql.DB and implements SyncStore using the
// bot_sync_proposals table created by the metrics schema migration.
type SyncProposalStore struct {
	db *sql.DB
}

// NewSyncProposalStore wraps a shared *sql.DB.
func NewSyncProposalStore(db *sql.DB) *SyncProposalStore {
	return &SyncProposalStore{db: db}
}

// GetSyncProposal returns the pending sync proposal for a thread.
// Returns ("", 0, nil, nil) when no row exists.
func (s *SyncProposalStore) GetSyncProposal(ctx context.Context, key ThreadKey) (proposalID string, commentID int64, points []SyncPoint, err error) {
	const q = `SELECT proposal_id, comment_id, points FROM bot_sync_proposals WHERE thread_key = ?`
	var pointsJSON string
	err = s.db.QueryRowContext(ctx, q, key.String()).Scan(&proposalID, &commentID, &pointsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil, nil
	}
	if err != nil {
		return "", 0, nil, fmt.Errorf("get sync proposal: %w", err)
	}
	if pointsJSON != "" {
		if jsonErr := json.Unmarshal([]byte(pointsJSON), &points); jsonErr != nil {
			return "", 0, nil, fmt.Errorf("decode sync points: %w", jsonErr)
		}
	}
	return proposalID, commentID, points, nil
}

// SetSyncProposal upserts a sync proposal for a thread.
func (s *SyncProposalStore) SetSyncProposal(ctx context.Context, key ThreadKey, proposalID string, commentID int64, points []SyncPoint) error {
	pointsJSON, err := json.Marshal(points)
	if err != nil {
		return fmt.Errorf("encode sync points: %w", err)
	}
	const q = `
INSERT INTO bot_sync_proposals (thread_key, proposal_id, comment_id, points, created_at, updated_at)
VALUES (?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    proposal_id = excluded.proposal_id,
    comment_id  = excluded.comment_id,
    points      = excluded.points,
    updated_at  = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	if _, err := s.db.ExecContext(ctx, q, key.String(), proposalID, commentID, string(pointsJSON)); err != nil {
		return fmt.Errorf("set sync proposal: %w", err)
	}
	return nil
}

// ClearSyncProposal removes a pending sync proposal for a thread.
func (s *SyncProposalStore) ClearSyncProposal(ctx context.Context, key ThreadKey) error {
	const q = `DELETE FROM bot_sync_proposals WHERE thread_key = ?`
	if _, err := s.db.ExecContext(ctx, q, key.String()); err != nil {
		return fmt.Errorf("clear sync proposal: %w", err)
	}
	return nil
}
