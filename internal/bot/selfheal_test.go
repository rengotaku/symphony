package bot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeJSONL plants a per-session JSONL where ClaudeProjectsDir says claude
// will look for it. Helper kept tiny because every test exercises exactly
// the same layout — chmod 700 mirrors EnsureClaudeProjectsDir so a hostile
// process can't read another user's transcript.
func writeJSONL(t *testing.T, home, worktreePath, sessionID string) {
	t.Helper()
	dir := ClaudeProjectsDir(home, worktreePath)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, sessionID+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
}

// TestSelfHealSessions_InvalidatesOnlyMissingJSONL is the regression test
// for #111: rows whose JSONL physically exists at the new encoded cwd MUST
// be left alone, and only rows whose JSONL is missing get their session_id
// cleared. Anything else would either reset healthy sessions (regression)
// or leave the stale "No conversation found" mention failure in place.
func TestSelfHealSessions_InvalidatesOnlyMissingJSONL(t *testing.T) {
	home := t.TempDir()
	s, cleanup := openTestThreadStore(t)
	defer cleanup()
	ctx := context.Background()

	// Row 1: JSONL exists at the new cwd — must survive.
	healthyKey := ThreadKey{NameWithOwner: "o/r", Number: 1}
	healthyPath := filepath.Join(home, "wt-healthy")
	require.NoError(t, os.MkdirAll(healthyPath, 0o755))
	writeJSONL(t, home, healthyPath, "healthy-session")
	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    healthyKey,
		SessionID:    "healthy-session",
		WorktreePath: healthyPath,
	}))

	// Row 2: JSONL absent — this is the #111 case, must be invalidated.
	staleKey := ThreadKey{NameWithOwner: "o/r", Number: 2}
	stalePath := filepath.Join(home, "wt-stale")
	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    staleKey,
		SessionID:    "stale-session",
		WorktreePath: stalePath,
	}))

	// Row 3: never had a session — uninvolved, must not be touched.
	noSessionKey := ThreadKey{NameWithOwner: "o/r", Number: 3}
	require.NoError(t, s.Upsert(ctx, ThreadState{ThreadKey: noSessionKey}))

	report, err := SelfHealSessions(ctx, s, home)
	require.NoError(t, err)
	assert.Equal(t, 2, report.Checked, "only rows with session_id != '' are visited")
	assert.Equal(t, 1, report.Invalidated)

	// Healthy survived.
	got, ok, err := s.Get(ctx, healthyKey)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "healthy-session", got.SessionID)
	assert.Equal(t, healthyPath, got.WorktreePath, "worktree_path must be preserved")

	// Stale got cleared but the rest of the row (worktree_path) survived
	// so the next mention can still resolve the worktree.
	got, ok, err = s.Get(ctx, staleKey)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "", got.SessionID, "stale session_id must be cleared")
	assert.Equal(t, stalePath, got.WorktreePath, "worktree_path must be preserved across self-heal")

	// No-session row untouched.
	got, ok, err = s.Get(ctx, noSessionKey)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "", got.SessionID)
}

// TestSelfHealSessions_EmptyDB is the no-op floor: a daemon starting against
// a freshly-migrated DB must complete the pass with no errors and zero
// counts. This protects the wiring in cmd/daemon.go from a future change
// that accidentally turns "no rows" into an error.
func TestSelfHealSessions_EmptyDB(t *testing.T) {
	home := t.TempDir()
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	report, err := SelfHealSessions(context.Background(), s, home)
	require.NoError(t, err)
	assert.Equal(t, 0, report.Checked)
	assert.Equal(t, 0, report.Invalidated)
}

// TestSelfHealSessions_NilStoreReturnsError guards against the daemon
// wiring accidentally passing a nil store (e.g. a future refactor that
// reorders init). The function must surface that as an error rather than
// nil-deref on the SELECT.
func TestSelfHealSessions_NilStoreReturnsError(t *testing.T) {
	_, err := SelfHealSessions(context.Background(), nil, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil thread store")
}

// TestSelfHealSessions_PreservesEmptyByteJSONL guards the "do not widen the
// clear condition" rule from #111: a 0-byte JSONL is a valid in-progress
// session (claude has just opened the transcript and not flushed yet), so
// self-heal MUST treat presence-only — never the size — as the criterion.
func TestSelfHealSessions_PreservesEmptyByteJSONL(t *testing.T) {
	home := t.TempDir()
	s, cleanup := openTestThreadStore(t)
	defer cleanup()
	ctx := context.Background()

	key := ThreadKey{NameWithOwner: "o/r", Number: 10}
	wt := filepath.Join(home, "wt-fresh")
	require.NoError(t, os.MkdirAll(wt, 0o755))
	dir := ClaudeProjectsDir(home, wt)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	// 0-byte JSONL — claude --session-id has just allocated the file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fresh.jsonl"), nil, 0o600))

	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    key,
		SessionID:    "fresh",
		WorktreePath: wt,
	}))

	report, err := SelfHealSessions(ctx, s, home)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Checked)
	assert.Equal(t, 0, report.Invalidated, "0-byte JSONL is valid (in-progress session); must not be cleared")

	got, _, _ := s.Get(ctx, key)
	assert.Equal(t, "fresh", got.SessionID)
}

// TestParseThreadKey covers the round-trip used by the self-heal SELECT:
// ListSessionRows reads thread_key TEXT and must parse back to the same
// struct the rest of the bot package uses for ClearSession / dispatch.
func TestParseThreadKey(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    ThreadKey
		wantErr string
	}{
		{in: "rengotaku/symphony#42", want: ThreadKey{NameWithOwner: "rengotaku/symphony", Number: 42}},
		{in: "o/r#1", want: ThreadKey{NameWithOwner: "o/r", Number: 1}},
		{in: "missing-hash", wantErr: "missing '#'"},
		{in: "o/r#notanumber", wantErr: "thread_key number"},
		{in: "#42", wantErr: "empty NameWithOwner"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseThreadKey(tc.in)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			// Round-trip: parse(stringify) == identity for valid inputs.
			assert.Equal(t, tc.in, got.String())
		})
	}
}

// TestSelfHealSessions_StatPermissionDeniedLeavesRow is the third rail of
// the spec: any non-IsNotExist Stat error (e.g. EACCES on a parent dir)
// must NOT trigger invalidation. Mistaking transient I/O failures for
// missing files would mass-invalidate active sessions during e.g. a
// briefly-broken mount.
//
// We simulate "Stat returns an error that is not IsNotExist" by chmod 000
// on the parent dir so the lookup itself fails. The test is skipped when
// running as root (chmod is ignored), which is the case in some CI envs.
func TestSelfHealSessions_StatPermissionDeniedLeavesRow(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 ineffective under root; skipping permission-denied case")
	}
	home := t.TempDir()
	s, cleanup := openTestThreadStore(t)
	defer cleanup()
	ctx := context.Background()

	key := ThreadKey{NameWithOwner: "o/r", Number: 7}
	wt := filepath.Join(home, "wt-blocked")
	require.NoError(t, os.MkdirAll(wt, 0o755))
	dir := ClaudeProjectsDir(home, wt)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "blocked.jsonl"), []byte("{}"), 0o600))
	// Block read on the projects dir itself so os.Stat on the JSONL fails
	// with EACCES (not IsNotExist).
	require.NoError(t, os.Chmod(dir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	require.NoError(t, s.UpsertSession(ctx, ThreadState{
		ThreadKey:    key,
		SessionID:    "blocked",
		WorktreePath: wt,
	}))

	report, err := SelfHealSessions(ctx, s, home)
	require.NoError(t, err)
	assert.Equal(t, 1, report.Checked)
	assert.Equal(t, 0, report.Invalidated, "non-IsNotExist Stat errors must NOT invalidate the row")

	got, _, _ := s.Get(ctx, key)
	assert.Equal(t, "blocked", got.SessionID, "session_id must survive a transient permission error")
}

// TestThreadStore_ClearSession_NoRowIsNoOp guards the "concurrent admin
// delete" race the function deliberately tolerates: UPDATE that affects
// zero rows must not error, because the caller in the WARN loop would
// surface a misleading "row gone" message on every benign race.
func TestThreadStore_ClearSession_NoRowIsNoOp(t *testing.T) {
	s, cleanup := openTestThreadStore(t)
	defer cleanup()

	err := s.ClearSession(context.Background(), ThreadKey{NameWithOwner: "ghost/repo", Number: 999})
	require.NoError(t, err)
}

// Sanity-check on the encoded path so a future change to ClaudeProjectsDir
// (e.g. a different encoding) doesn't break the self-heal in a way the
// other tests would miss (they all go through the same helper).
func TestClaudeProjectsDir_EncodesSlashesAndDots(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "u")

	got := ClaudeProjectsDir(home, "/a/b/c")
	want := filepath.Join(home, ".claude", "projects", "-a-b-c")
	assert.Equal(t, want, got)
	assert.True(t, strings.HasSuffix(got, "-a-b-c"))

	// Issue #114: '.' must be replaced too — self-heal walks
	// `<ClaudeProjectsDir>/<sid>.jsonl` to decide if the row is stale, and
	// if the encoding doesn't match what claude itself uses, *every* row
	// under a ~/.symphony/ worktree would be invalidated falsely.
	got = ClaudeProjectsDir(home, "/a/.dot/c")
	want = filepath.Join(home, ".claude", "projects", "-a--dot-c")
	assert.Equal(t, want, got)
}
