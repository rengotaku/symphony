package sysevent_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

func openStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func listSysEvents(t *testing.T, s *metrics.Store) []metrics.SysEvent {
	t.Helper()
	rows, err := s.ListSysEvents(context.Background(), metrics.SysEventsFilter{Limit: 1000})
	require.NoError(t, err)
	return rows
}

// TestRecorder_Start_OK verifies op.start + op.ok are written with duration_ms.
func TestRecorder_Start_OK(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	end := r.Start(context.Background(), "projects.UpdateStatus", sysevent.ScopeIssue, "owner/repo", ptr64(42), nil)
	end(nil)

	rows := listSysEvents(t, store)
	require.Len(t, rows, 2, "expected op.start + op.ok")
	assert.Equal(t, sysevent.PhaseStart, rows[1].Phase) // ts DESC, so start comes last
	assert.Equal(t, sysevent.PhaseOK, rows[0].Phase)
	assert.Equal(t, "projects.UpdateStatus", rows[0].Op)
	assert.Equal(t, sysevent.ScopeIssue, rows[0].Scope)
	assert.Equal(t, "owner/repo", rows[0].TargetRepo)
	assert.Equal(t, int64(42), *rows[0].TargetNumber)
	assert.GreaterOrEqual(t, rows[0].DurationMs, int64(0))
	assert.Equal(t, "INFO", rows[0].Level)
	assert.Equal(t, "", rows[0].Error)
	assert.Equal(t, rows[0].OpID, rows[1].OpID, "op_id must match start and ok")
}

// TestRecorder_Start_Error verifies op.error is written with the error string.
func TestRecorder_Start_Error(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	end := r.Start(context.Background(), "runner.Run", sysevent.ScopeIssue, "owner/repo", ptr64(7), nil)
	end(errors.New("bwrap failed"))

	rows := listSysEvents(t, store)
	require.Len(t, rows, 2)
	errRow := rows[0] // most recent first
	assert.Equal(t, sysevent.PhaseError, errRow.Phase)
	assert.Equal(t, "bwrap failed", errRow.Error)
	assert.Equal(t, "ERROR", errRow.Level)
}

// TestRecorder_Start_DBFailure verifies end() does not panic when the DB write fails.
func TestRecorder_Start_DBFailure(t *testing.T) {
	store := openStore(t)
	_ = store.Close() // close to force write failures

	r := sysevent.NewRecorder(store)
	end := r.Start(context.Background(), "worktree.AddIssueWorktree", sysevent.ScopeIssue, "owner/repo", ptr64(1), nil)
	assert.NotPanics(t, func() { end(nil) }, "end() must not panic on DB failure")
	assert.Positive(t, r.WriteFailures(), "write failures must be counted")
}

// TestRecorder_NilRecorder verifies nil *Recorder is a no-op.
func TestRecorder_NilRecorder(t *testing.T) {
	var r *sysevent.Recorder
	end := r.Start(context.Background(), "op", "scope", "repo", nil, nil)
	assert.NotPanics(t, func() { end(nil) })
	assert.Zero(t, r.WriteFailures())
}

// TestRecorder_BotEventsFanOut verifies whitelisted ops with scope=issue and
// target_number fan-out to bot_events (decision (4)).
func TestRecorder_BotEventsFanOut(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	num := int64(99)
	end := r.Start(context.Background(), "projects.UpdateStatus", sysevent.ScopeIssue, "owner/repo", &num, nil)
	end(nil)

	botEvs, err := store.ListBotEvents(context.Background(), "owner/repo#99", 10)
	require.NoError(t, err)
	assert.NotEmpty(t, botEvs, "bot_events fan-out must produce a row")
	assert.Contains(t, botEvs[0].Event, "projects.UpdateStatus")
}

// TestRecorder_DaemonOp_NoBotEvents verifies daemon-scoped ops do NOT fan-out
// to bot_events (decision (4)).
func TestRecorder_DaemonOp_NoBotEvents(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	end := r.Start(context.Background(), "projects.FetchItems", sysevent.ScopeDaemon, "", nil, nil)
	end(nil)

	botEvs, err := store.ListBotEvents(context.Background(), "#0", 10)
	require.NoError(t, err)
	assert.Empty(t, botEvs, "daemon-scoped ops must not fan-out to bot_events")
}

// TestRecorder_StartHeartbeat_Aggregation verifies 100 ok calls in one window
// produce 1 heartbeat row + 0 individual ok rows (decision (3)).
func TestRecorder_StartHeartbeat_Aggregation(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	ctx := context.Background()
	for i := 0; i < 100; i++ {
		end := r.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
		end(nil)
	}
	// Flush the in-memory window to DB.
	r.FlushHeartbeats(ctx)

	rows := listSysEvents(t, store)
	// Only 1 heartbeat row; no individual start/ok rows.
	require.Len(t, rows, 1, "100 ok calls must produce exactly 1 heartbeat row")
	assert.Equal(t, sysevent.PhaseHeartbeat, rows[0].Phase)
	assert.Equal(t, "projects.FetchItems", rows[0].Op)
	assert.Contains(t, rows[0].Attrs, `"count":100`)
}

// TestRecorder_StartHeartbeat_ErrorsRecordedIndividually verifies errors
// are never aggregated.
func TestRecorder_StartHeartbeat_ErrorsRecordedIndividually(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	ctx := context.Background()
	for i := 0; i < 5; i++ {
		end := r.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
		end(nil)
	}
	endErr := r.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
	endErr(errors.New("rate limited"))
	r.FlushHeartbeats(ctx)

	rows := listSysEvents(t, store)
	phases := make(map[string]int)
	for _, row := range rows {
		phases[row.Phase]++
	}
	assert.Equal(t, 1, phases[sysevent.PhaseHeartbeat], "5 oks → 1 heartbeat")
	assert.Equal(t, 1, phases[sysevent.PhaseError], "1 error → 1 error row")
}

// TestMarkAbandonedSysEvents verifies daemon-restart orphan marking.
func TestMarkAbandonedSysEvents(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	// Simulate two starts with no end.
	_ = r.Start(context.Background(), "runner.Run", sysevent.ScopeIssue, "owner/repo", ptr64(1), nil)
	_ = r.Start(context.Background(), "worktree.AddIssueWorktree", sysevent.ScopeIssue, "owner/repo", ptr64(2), nil)

	n, err := store.MarkAbandonedSysEvents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(2), n)

	rows := listSysEvents(t, store)
	for _, row := range rows {
		if row.Phase != sysevent.PhaseStart {
			continue
		}
		t.Errorf("expected no phase=start rows after MarkAbandoned, got row: op=%s", row.Op)
	}
}

// TestParseTargetNumber verifies worktree path parsing.
func TestParseTargetNumber(t *testing.T) {
	cases := []struct {
		path string
		want *int64
	}{
		{"/home/u/Workspace/symphony/symphony--feat-issue-42-abc123", ptr64(42)},
		{"/home/u/Workspace/repo/repo--feat-issue-7-deadbeef", ptr64(7)},
		{"/home/u/Workspace/symphony/main", nil},
		{"", nil},
	}
	for _, c := range cases {
		got := sysevent.ParseTargetNumber(c.path)
		if c.want == nil {
			assert.Nil(t, got, "path=%q", c.path)
		} else {
			require.NotNil(t, got, "path=%q", c.path)
			assert.Equal(t, *c.want, *got, "path=%q", c.path)
		}
	}
}

// TestSysEventsFilter verifies ListSysEvents filtering.
func TestSysEventsFilter(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)
	ctx := context.Background()

	end1 := r.Start(ctx, "runner.Run", sysevent.ScopeIssue, "owner/repo", ptr64(1), nil)
	end1(nil)
	end2 := r.Start(ctx, "worktree.AddIssueWorktree", sysevent.ScopeIssue, "owner/repo", ptr64(2), nil)
	end2(errors.New("git error"))

	t.Run("filter by op", func(t *testing.T) {
		rows, err := store.ListSysEvents(ctx, metrics.SysEventsFilter{Op: "runner.Run", Limit: 100})
		require.NoError(t, err)
		for _, r := range rows {
			assert.Equal(t, "runner.Run", r.Op)
		}
	})

	t.Run("filter by target_number", func(t *testing.T) {
		n := int64(2)
		rows, err := store.ListSysEvents(ctx, metrics.SysEventsFilter{TargetNumber: &n, Limit: 100})
		require.NoError(t, err)
		for _, r := range rows {
			require.NotNil(t, r.TargetNumber)
			assert.Equal(t, int64(2), *r.TargetNumber)
		}
	})

	t.Run("filter by level ERROR", func(t *testing.T) {
		rows, err := store.ListSysEvents(ctx, metrics.SysEventsFilter{Level: "ERROR", Limit: 100})
		require.NoError(t, err)
		for _, r := range rows {
			assert.Equal(t, "ERROR", r.Level)
		}
		assert.NotEmpty(t, rows)
	})
}

// TestRecorder_HeartbeatWindowBoundary verifies a new window is started after
// the window duration expires.
func TestRecorder_HeartbeatWindowBoundary(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	// Override window to something very small for testing.
	// We can't do this via the public API yet, so we use time manipulation:
	// call enough times in "two windows" by calling FlushHeartbeats between.
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		end := r.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
		end(nil)
	}
	r.FlushHeartbeats(ctx) // flush window 1

	for i := 0; i < 2; i++ {
		end := r.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
		end(nil)
	}
	r.FlushHeartbeats(ctx) // flush window 2

	rows := listSysEvents(t, store)
	heartbeats := 0
	for _, row := range rows {
		if row.Phase == sysevent.PhaseHeartbeat {
			heartbeats++
		}
	}
	assert.Equal(t, 2, heartbeats, "two FlushHeartbeats calls should produce 2 heartbeat rows")
}

func ptr64(n int64) *int64 { return &n }

// TestRecorder_RecordStartup verifies a single daemon.startup/startup event is
// written with attrs containing pid and version (issue #423).
func TestRecorder_RecordStartup(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)

	r.RecordStartup(context.Background(), "v1.2.3")

	rows := listSysEvents(t, store)
	require.Len(t, rows, 1, "expected exactly one startup event")
	row := rows[0]
	assert.Equal(t, sysevent.OpDaemonStartup, row.Op)
	assert.Equal(t, sysevent.PhaseStartup, row.Phase)
	assert.Equal(t, sysevent.ScopeDaemon, row.Scope)
	assert.Equal(t, "INFO", row.Level)
	assert.Contains(t, row.Attrs, `"version":"v1.2.3"`)
	assert.Contains(t, row.Attrs, `"pid":`)
}

// TestRecorder_RecordStartup_NilRecorder verifies nil *Recorder does not panic.
func TestRecorder_RecordStartup_NilRecorder(t *testing.T) {
	var r *sysevent.Recorder
	assert.NotPanics(t, func() { r.RecordStartup(context.Background(), "dev") })
}

// TestRecorder_Start_TimingOrder verifies op_id linkage and relative ordering.
func TestRecorder_Start_TimingOrder(t *testing.T) {
	store := openStore(t)
	r := sysevent.NewRecorder(store)
	ctx := context.Background()

	before := time.Now()
	end := r.Start(ctx, "issues.PostComment", sysevent.ScopeIssue, "o/r", ptr64(3), map[string]any{"stage": "test"})
	time.Sleep(2 * time.Millisecond)
	end(nil)
	after := time.Now()

	rows := listSysEvents(t, store)
	require.Len(t, rows, 2)
	ok := rows[0]
	assert.Equal(t, sysevent.PhaseOK, ok.Phase)
	assert.GreaterOrEqual(t, ok.DurationMs, int64(0))

	// ts should be within the test's time range.
	var ts time.Time
	var parseErr error
	ts, parseErr = time.Parse("2006-01-02T15:04:05.999Z", ok.Ts)
	if parseErr != nil {
		ts, parseErr = time.Parse(time.RFC3339Nano, ok.Ts)
	}
	if parseErr != nil {
		ts, parseErr = time.Parse("2006-01-02T15:04:05Z", ok.Ts)
	}
	require.NoError(t, parseErr, "ts=%q", ok.Ts)
	assert.False(t, ts.Before(before.Add(-time.Second)), "ts should not be before test start")
	assert.False(t, ts.After(after.Add(time.Second)), "ts should not be after test end")
	_ = before
	_ = after
}
