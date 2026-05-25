package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// openTestMentionStore opens a :memory: SQLite via the metrics package so
// the bot_mentions migration runs end-to-end. Using the real schema keeps
// these tests honest against future DDL drift.
func openTestMentionStore(t *testing.T) (store *MentionStore, cleanup func()) {
	t.Helper()
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	return NewMentionStore(ms.StateDB()), func() { _ = ms.Close() }
}

func mentionKey() ThreadKey {
	return ThreadKey{NameWithOwner: "owner/repo", Number: 42}
}

// TestMentionStore_GetMissingReturnsUnknown — a comment id that has never
// been seen must report exists=false so callers can distinguish "no state"
// from "state is RECEIVED" (both legitimate "should process" outcomes,
// but only the latter is recorded).
func TestMentionStore_GetMissingReturnsUnknown(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()

	state, exists, err := s.GetState(context.Background(), 12345)
	require.NoError(t, err)
	assert.False(t, exists)
	assert.Equal(t, MentionStateUnknown, state)
}

// TestMentionStore_MarkReceivedCreatesRow — MarkReceived is the first
// transition; it must idempotently insert a row at state=RECEIVED.
func TestMentionStore_MarkReceivedCreatesRow(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()

	require.NoError(t, s.MarkReceived(ctx, 1001, mentionKey()))

	state, exists, err := s.GetState(ctx, 1001)
	require.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, MentionStateReceived, state)
}

// TestMentionStore_MarkReceivedIdempotent — re-calling MarkReceived on a
// mention already in IN_FLIGHT must NOT roll back to RECEIVED. The poller
// can re-deliver the same comment id (after restart, ETag miss, etc.) and
// we must not lose progress.
func TestMentionStore_MarkReceivedIdempotent(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()

	require.NoError(t, s.MarkReceived(ctx, 1002, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, 1002))
	require.NoError(t, s.MarkReceived(ctx, 1002, mentionKey()),
		"redelivery of the same comment must be idempotent")

	state, _, err := s.GetState(ctx, 1002)
	require.NoError(t, err)
	assert.Equal(t, MentionStateInFlight, state,
		"second MarkReceived must NOT downgrade IN_FLIGHT")
}

// TestMentionStore_FullHappyPath — RECEIVED → IN_FLIGHT → RESPONDED is
// the canonical flow for a pool turn that completes successfully.
func TestMentionStore_FullHappyPath(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()
	const id = 1003

	require.NoError(t, s.MarkReceived(ctx, id, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, id))
	require.NoError(t, s.MarkResponded(ctx, id))

	state, _, err := s.GetState(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, MentionStateResponded, state)

	responded, err := s.IsResponded(ctx, id)
	require.NoError(t, err)
	assert.True(t, responded)
}

// TestMentionStore_FailedPath — RECEIVED → IN_FLIGHT → FAILED for a pool
// turn that aborts (timeout, sandbox error, etc.). The dispatcher then
// runs the fallback path; #221 reads IsResponded to gate that decision,
// but FAILED rows are NOT responded so fallback must proceed.
func TestMentionStore_FailedPath(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()
	const id = 1004

	require.NoError(t, s.MarkReceived(ctx, id, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, id))
	require.NoError(t, s.MarkFailed(ctx, id))

	state, _, err := s.GetState(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, MentionStateFailed, state)

	responded, err := s.IsResponded(ctx, id)
	require.NoError(t, err)
	assert.False(t, responded, "FAILED must NOT mask the fallback path")
}

// TestMentionStore_IsRespondedOnUnknown — the fallback path queries
// IsResponded before doing anything. A comment id we have never seen
// must be reported as "not responded" so the fallback proceeds (the
// pool died before it could even MarkReceived).
func TestMentionStore_IsRespondedOnUnknown(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()

	responded, err := s.IsResponded(context.Background(), 9999)
	require.NoError(t, err)
	assert.False(t, responded)
}

// TestMentionStore_RespondedSkipsFallback — the central contract from
// #236: once a mention is RESPONDED, the fallback path must skip it
// (`IsResponded == true`) so duplicate GitHub comments are impossible.
// Simulates "pool answered T+1.20 → SIGKILL T+1.21 → fallback at T+1.22
// reads bot_mentions and skips".
func TestMentionStore_RespondedSkipsFallback(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()
	const id = 1005

	// Pool path.
	require.NoError(t, s.MarkReceived(ctx, id, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, id))
	require.NoError(t, s.MarkResponded(ctx, id))

	// Fallback gate.
	responded, err := s.IsResponded(ctx, id)
	require.NoError(t, err)
	assert.True(t, responded, "fallback gate must report true for RESPONDED rows")
}

// TestMentionStore_PerCommentIDIsolation — state changes on one
// comment_id must not bleed into another (PK isolation).
func TestMentionStore_PerCommentIDIsolation(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()

	require.NoError(t, s.MarkReceived(ctx, 1006, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, 1006))
	require.NoError(t, s.MarkResponded(ctx, 1006))

	require.NoError(t, s.MarkReceived(ctx, 1007, mentionKey()))
	state, _, err := s.GetState(ctx, 1007)
	require.NoError(t, err)
	assert.Equal(t, MentionStateReceived, state)

	responded, err := s.IsResponded(ctx, 1007)
	require.NoError(t, err)
	assert.False(t, responded)
}

// TestMentionStore_MarkRespondedOnFreshRow — production sometimes wires
// only MarkResponded without explicit MarkReceived (e.g. legacy callers
// that haven't been routed through the RECEIVED step yet). The store
// must accept this as an upsert so RESPONDED is the source of truth.
func TestMentionStore_MarkRespondedOnFreshRow(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()

	require.NoError(t, s.MarkResponded(context.Background(), 1008))

	responded, err := s.IsResponded(ctx, 1008)
	require.NoError(t, err)
	assert.True(t, responded)
}

// TestMentionStore_RaceWindowScenarioPoC233 — re-enactment of the
// PoC #233 race window:
//
//	T+0.00 poller delivers comment 1009 → MarkReceived
//	T+1.20 pool finishes turn, postReply succeeds → MarkResponded
//	T+1.21 SIGKILL (assistant jsonl row lost — not modeled here)
//	T+1.22 dispatcher detects pool death, fallback queries IsResponded
//	       → must be true → fallback skips
//
// This is the DoD contract from #236.
func TestMentionStore_RaceWindowScenarioPoC233(t *testing.T) {
	s, cleanup := openTestMentionStore(t)
	defer cleanup()
	ctx := context.Background()
	const id = 1009

	require.NoError(t, s.MarkReceived(ctx, id, mentionKey()))
	require.NoError(t, s.MarkInFlight(ctx, id))
	require.NoError(t, s.MarkResponded(ctx, id))
	// pool dies here — no further state change happens

	responded, err := s.IsResponded(ctx, id)
	require.NoError(t, err)
	assert.True(t, responded,
		"fallback must skip a mention that pool already responded to")
}
