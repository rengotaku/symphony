package worktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/githubapi"
	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

// ── helpers ──────────────────────────────────────────────────────────────────

func openGCStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(":memory:")
	require.NoError(t, err, "open in-memory store")
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newGCRecorder(store *metrics.Store) *sysevent.Recorder {
	return sysevent.NewRecorder(store)
}

func listSysEventsGC(t *testing.T, store *metrics.Store) []metrics.SysEvent {
	t.Helper()
	rows, err := store.ListSysEvents(context.Background(), metrics.SysEventsFilter{Limit: 1000})
	require.NoError(t, err)
	return rows
}

// mockIssueStateClient lets tests control the GitHub issue state response.
type mockIssueStateClient struct {
	states map[string]githubapi.IssueState // key: "owner/repo#number"
	err    error
}

func (m *mockIssueStateClient) GetIssueState(_ context.Context, owner, repo string, number int) (githubapi.IssueState, error) {
	if m.err != nil {
		return 0, m.err
	}
	key := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	s, ok := m.states[key]
	if !ok {
		return githubapi.IssueOpen, nil
	}
	return s, nil
}

func (m *mockIssueStateClient) GetIssueStates(ctx context.Context, refs []githubapi.IssueRef) (map[githubapi.IssueRef]githubapi.IssueState, error) {
	out := make(map[githubapi.IssueRef]githubapi.IssueState)
	for _, r := range refs {
		s, err := m.GetIssueState(ctx, r.Owner, r.Repo, r.Number)
		if err != nil {
			return nil, err
		}
		out[r] = s
	}
	return out, nil
}

// mockPRStateClient lets tests control the GitHub PR state response.
type mockPRStateClient struct {
	states map[string]githubapi.PRState // key: "owner/repo#number"
	err    error
}

func (m *mockPRStateClient) GetPRState(_ context.Context, owner, repo string, number int) (githubapi.PRState, error) {
	if m.err != nil {
		return 0, m.err
	}
	key := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	s, ok := m.states[key]
	if !ok {
		return githubapi.Open, nil
	}
	return s, nil
}

func (m *mockPRStateClient) GetPRStates(ctx context.Context, refs []githubapi.PRRef) (map[githubapi.PRRef]githubapi.PRState, error) {
	out := make(map[githubapi.PRRef]githubapi.PRState)
	for _, r := range refs {
		s, err := m.GetPRState(ctx, r.Owner, r.Repo, r.Number)
		if err != nil {
			return nil, err
		}
		out[r] = s
	}
	return out, nil
}

// mockGCGitRunner records which git calls were made and optionally errors.
type mockGCGitRunner struct {
	worktreeRemoveErr error
	branchDeleteErr   error
	removes           []string // paths passed to worktreeRemove
	branches          []string // branches passed to branchDelete
}

func (m *mockGCGitRunner) worktreeRemove(_ context.Context, _, path string) error {
	m.removes = append(m.removes, path)
	return m.worktreeRemoveErr
}

func (m *mockGCGitRunner) branchDelete(_ context.Context, _, branch string) error {
	m.branches = append(m.branches, branch)
	return m.branchDeleteErr
}

// seedWorktree inserts a row into bot_issue_worktrees and creates the directory
// on disk (writing .symphony-meta.json with the given createdBy value).
// Returns the absolute path.
func seedWorktree(t *testing.T, store *metrics.Store, threadKey, branch, createdBy string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "worktree")
	require.NoError(t, os.MkdirAll(path, 0o755))
	if createdBy != "" {
		require.NoError(t, WriteWorktreeMeta(path, createdBy))
	}
	err := store.RecordIssueWorktree(context.Background(), threadKey, path, branch, "deadbeef")
	require.NoError(t, err)
	return path
}

// seedPR inserts a bot_issue_prs row.
func seedPR(t *testing.T, store *metrics.Store, threadKey string, prNumber int) {
	t.Helper()
	err := store.RecordIssuePR(context.Background(), threadKey, prNumber,
		fmt.Sprintf("https://github.com/o/r/pull/%d", prNumber))
	require.NoError(t, err)
}

func newTestScanner(
	store *metrics.Store,
	issueClient githubapi.IssueStateClient,
	prClient githubapi.PRStateClient,
	rec *sysevent.Recorder,
	workspaceDir string,
	git gcGitRunner,
) *GCScanner {
	s := NewGCScanner(store, issueClient, prClient, rec, workspaceDir)
	s.git = git
	return s
}

// ── tests ─────────────────────────────────────────────────────────────────────

// TestListGCCandidates_JoinQuery verifies that ListGCCandidates returns
// active worktrees with their highest pr_number (LEFT JOIN), and that
// worktrees with removed_at set are excluded.
func TestListGCCandidates_JoinQuery(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)

	// Seed: o/r#1 has two PRs (10, 20); o/r#2 has no PR; o/r#3 is soft-deleted.
	require.NoError(t, store.RecordIssueWorktree(ctx, "o/r#1", "/wt/1", "feat/1", "abc"))
	require.NoError(t, store.RecordIssueWorktree(ctx, "o/r#2", "/wt/2", "feat/2", "def"))
	require.NoError(t, store.RecordIssueWorktree(ctx, "o/r#3", "/wt/3", "feat/3", "ghi"))
	require.NoError(t, store.MarkIssueWorktreeRemoved(ctx, "o/r#3", "/wt/3"))

	require.NoError(t, store.RecordIssuePR(ctx, "o/r#1", 10, "https://github.com/o/r/pull/10"))
	require.NoError(t, store.RecordIssuePR(ctx, "o/r#1", 20, "https://github.com/o/r/pull/20"))

	candidates, err := store.ListGCCandidates(ctx)
	require.NoError(t, err)

	assert.Len(t, candidates, 2, "soft-deleted row must not appear")

	byThreadKey := map[string]metrics.GCCandidate{}
	for _, c := range candidates {
		byThreadKey[c.ThreadKey] = c
	}

	c1 := byThreadKey["o/r#1"]
	assert.Equal(t, "/wt/1", c1.Path)
	assert.Equal(t, "feat/1", c1.Branch)
	assert.Equal(t, 20, c1.PRNumber, "should return highest pr_number")

	c2 := byThreadKey["o/r#2"]
	assert.Equal(t, "/wt/2", c2.Path)
	assert.Equal(t, 0, c2.PRNumber, "no PR → PRNumber must be 0")
}

// TestGCScanner_ManualProtection verifies that a worktree with
// created_by=manual is skipped and a gc_skipped(reason: manual) event is
// recorded; the path is not touched.
func TestGCScanner_ManualProtection(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	path := seedWorktree(t, store, "o/r#1", "feat/issue-1-abcd1234", "manual")
	seedPR(t, store, "o/r#1", 42)

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#1": githubapi.IssueClosed},
	}
	prClient := &mockPRStateClient{
		states: map[string]githubapi.PRState{"o/r#42": githubapi.Merged},
	}
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false))

	// Path must still exist.
	_, err := os.Stat(path)
	assert.NoError(t, err, "manual worktree must not be removed")

	// No git calls.
	assert.Empty(t, git.removes, "worktreeRemove must not be called for manual worktrees")

	// Exactly one gc_skipped event with reason=manual.
	events := listSysEventsGC(t, store)
	var skipped []metrics.SysEvent
	for _, ev := range events {
		if ev.Op == sysevent.OpWorktreeGCSkipped {
			skipped = append(skipped, ev)
		}
	}
	require.Len(t, skipped, 1)
	assert.Contains(t, skipped[0].Attrs, `"manual"`, "attrs must contain reason=manual")
}

// TestGCScanner_DryRun verifies that dry-run mode records gc_skipped (reason:
// dry_run) for confirmed candidates without touching the filesystem.
func TestGCScanner_DryRun(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	path := seedWorktree(t, store, "o/r#1", "feat/issue-1-abcd1234", "daemon")
	seedPR(t, store, "o/r#1", 42)

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#1": githubapi.IssueClosed},
	}
	prClient := &mockPRStateClient{
		states: map[string]githubapi.PRState{"o/r#42": githubapi.Merged},
	}
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, true /* dryRun */))

	// Path must still exist.
	_, statErr := os.Stat(path)
	assert.NoError(t, statErr, "dry-run must not remove the worktree")

	// No git calls.
	assert.Empty(t, git.removes, "worktreeRemove must not be called in dry-run mode")

	// DB row must still be active.
	candidates, err := store.ListGCCandidates(ctx)
	require.NoError(t, err)
	assert.Len(t, candidates, 1, "DB row must remain in dry-run mode")

	// gc_skipped with reason=dry_run must be recorded.
	events := listSysEventsGC(t, store)
	var skipped []metrics.SysEvent
	for _, ev := range events {
		if ev.Op == sysevent.OpWorktreeGCSkipped {
			skipped = append(skipped, ev)
		}
	}
	require.Len(t, skipped, 1)
	assert.Contains(t, skipped[0].Attrs, `"dry_run"`, "attrs must contain reason=dry_run")
	assert.Equal(t, "o/r", skipped[0].TargetRepo)
}

// TestGCScanner_DeleteMode verifies that delete mode acquires the repo lock,
// calls git worktree remove and git branch -d, soft-deletes the DB row, and
// records worktree.gc_removed.
func TestGCScanner_DeleteMode(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	workspaceDir := t.TempDir()
	path := seedWorktree(t, store, "o/r#1", "feat/issue-1-abcd1234", "daemon")
	seedPR(t, store, "o/r#1", 42)

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#1": githubapi.IssueClosed},
	}
	prClient := &mockPRStateClient{
		states: map[string]githubapi.PRState{"o/r#42": githubapi.Merged},
	}
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, workspaceDir, git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false /* delete mode */))

	// git worktree remove must have been called with the candidate path.
	assert.Equal(t, []string{path}, git.removes, "worktreeRemove must be called with candidate path")
	// git branch -d must have been called.
	assert.Equal(t, []string{"feat/issue-1-abcd1234"}, git.branches, "branchDelete must be called")

	// DB row must be soft-deleted (removed_at set).
	candidates, err := store.ListGCCandidates(ctx)
	require.NoError(t, err)
	assert.Empty(t, candidates, "DB row must be soft-deleted after removal")

	// gc_removed must be recorded; no gc_skipped.
	events := listSysEventsGC(t, store)
	var removed, skipped []metrics.SysEvent
	for _, ev := range events {
		switch ev.Op {
		case sysevent.OpWorktreeGCRemoved:
			removed = append(removed, ev)
		case sysevent.OpWorktreeGCSkipped:
			skipped = append(skipped, ev)
		}
	}
	assert.Len(t, removed, 1, "one gc_removed event must be recorded")
	assert.Empty(t, skipped, "no gc_skipped events expected in delete mode (success)")
	assert.Equal(t, "o/r", removed[0].TargetRepo)
	assert.Equal(t, int64(1), *removed[0].TargetNumber)
}

// TestGCScanner_NoPR_IssueClosedOnly verifies that when no PR is linked,
// a closed issue alone is sufficient to trigger GC.
func TestGCScanner_NoPR_IssueClosedOnly(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	seedWorktree(t, store, "o/r#5", "feat/issue-5-deadbeef", "daemon")
	// No PR seeded.

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#5": githubapi.IssueClosed},
	}
	prClient := &mockPRStateClient{} // should not be called
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false))

	assert.Equal(t, 1, len(git.removes), "worktreeRemove must be called when issue is closed with no PR")
}

// TestGCScanner_IssueOpen_Skipped verifies that an open issue keeps its
// worktree and no gc_skipped event is recorded (open issues are not candidates).
func TestGCScanner_IssueOpen_Skipped(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	seedWorktree(t, store, "o/r#7", "feat/issue-7-aabbccdd", "daemon")
	seedPR(t, store, "o/r#7", 77)

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#7": githubapi.IssueOpen},
	}
	prClient := &mockPRStateClient{}
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false))

	assert.Empty(t, git.removes, "open issue must not trigger removal")

	events := listSysEventsGC(t, store)
	for _, ev := range events {
		assert.NotEqual(t, sysevent.OpWorktreeGCSkipped, ev.Op,
			"no gc_skipped expected for open issues")
		assert.NotEqual(t, sysevent.OpWorktreeGCRemoved, ev.Op,
			"no gc_removed expected for open issues")
	}
}

// TestGCScanner_PRNotMerged_Skipped verifies that a closed issue with an
// unmerged PR records gc_skipped (reason: pr_not_merged).
func TestGCScanner_PRNotMerged_Skipped(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	seedWorktree(t, store, "o/r#9", "feat/issue-9-11223344", "daemon")
	seedPR(t, store, "o/r#9", 99)

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{"o/r#9": githubapi.IssueClosed},
	}
	prClient := &mockPRStateClient{
		states: map[string]githubapi.PRState{"o/r#99": githubapi.Open},
	}
	git := &mockGCGitRunner{}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false))

	assert.Empty(t, git.removes, "open PR must prevent removal")

	events := listSysEventsGC(t, store)
	var skipped []metrics.SysEvent
	for _, ev := range events {
		if ev.Op == sysevent.OpWorktreeGCSkipped {
			skipped = append(skipped, ev)
		}
	}
	require.Len(t, skipped, 1)
	assert.Contains(t, skipped[0].Attrs, gcReasonPRNotMerged)
}

// TestGCScanner_GitRemoveFailure verifies that a git worktree remove error
// causes a gc_skipped (reason: error: ...) event and does not abort the scan
// for subsequent candidates.
func TestGCScanner_GitRemoveFailure(t *testing.T) {
	ctx := context.Background()
	store := openGCStore(t)
	rec := newGCRecorder(store)

	seedWorktree(t, store, "o/r#10", "feat/issue-10-aabb1122", "daemon")
	seedWorktree(t, store, "o/r#11", "feat/issue-11-ccdd3344", "daemon")

	issueClient := &mockIssueStateClient{
		states: map[string]githubapi.IssueState{
			"o/r#10": githubapi.IssueClosed,
			"o/r#11": githubapi.IssueClosed,
		},
	}
	prClient := &mockPRStateClient{}
	git := &mockGCGitRunner{
		worktreeRemoveErr: fmt.Errorf("simulated git remove failure"),
	}

	scanner := newTestScanner(store, issueClient, prClient, rec, t.TempDir(), git)
	require.NoError(t, RunWorktreeGCOnce(ctx, scanner, false))

	// Both candidates attempted removal.
	assert.Len(t, git.removes, 2, "both candidates must be attempted")

	// Both result in gc_skipped (error) events.
	events := listSysEventsGC(t, store)
	var skipped []metrics.SysEvent
	for _, ev := range events {
		if ev.Op == sysevent.OpWorktreeGCSkipped {
			skipped = append(skipped, ev)
		}
	}
	assert.Len(t, skipped, 2, "each failure must produce one gc_skipped event")
	for _, ev := range skipped {
		assert.Contains(t, ev.Attrs, "error:", "skip reason must contain 'error:'")
	}
}

// TestParseGCThreadKey covers valid and invalid thread_key formats.
func TestParseGCThreadKey(t *testing.T) {
	cases := []struct {
		key     string
		owner   string
		repo    string
		num     int
		wantErr bool
	}{
		{key: "owner/repo#42", owner: "owner", repo: "repo", num: 42},
		{key: "rengotaku/symphony#641", owner: "rengotaku", repo: "symphony", num: 641},
		{key: "no-hash", wantErr: true},
		{key: "no/slash#42", owner: "no", repo: "slash", num: 42},
		{key: "noslash#42", wantErr: true},
		{key: "o/r#abc", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			owner, repo, num, err := parseGCThreadKey(tc.key)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.repo, repo)
			assert.Equal(t, tc.num, num)
		})
	}
}
