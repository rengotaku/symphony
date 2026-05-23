package bot

import (
	"context"
	"testing"
)

// fakeBackfillStore is a minimal IssueWorktreeBackfillStore used to assert
// what the backfill writes without needing a real SQLite file or git
// repo. Each method records its inputs so the test can verify the
// thread_key/path tuple produced from on-disk state.
type fakeBackfillStore struct {
	count     int
	countErr  error
	insertErr error
	inserts   []struct{ thread, path, branch, head string }
}

func (f *fakeBackfillStore) CountIssueWorktrees(_ context.Context) (int, error) {
	return f.count, f.countErr
}

func (f *fakeBackfillStore) RecordIssueWorktree(_ context.Context, threadKey, path, branch, head string) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.inserts = append(f.inserts, struct{ thread, path, branch, head string }{threadKey, path, branch, head})
	return nil
}

// TestBackfillIssueWorktrees_NoOpWhenSeeded verifies the existing-rows
// guard: when CountIssueWorktrees > 0 the function must not even attempt
// to read the workspace dir.
func TestBackfillIssueWorktrees_NoOpWhenSeeded(t *testing.T) {
	store := &fakeBackfillStore{count: 5}
	inserted, skipped := BackfillIssueWorktrees(context.Background(), store, "/nonexistent", nil)
	if inserted != 0 || skipped != 0 {
		t.Errorf("expected no-op when seeded; got inserted=%d skipped=%d", inserted, skipped)
	}
	if len(store.inserts) != 0 {
		t.Errorf("must not insert when table is non-empty; got %d rows", len(store.inserts))
	}
}

// TestBackfillIssueWorktrees_NoOpOnMissingWorkspace verifies the function
// silently no-ops when the workspace directory has never been created
// (fresh install case).
func TestBackfillIssueWorktrees_NoOpOnMissingWorkspace(t *testing.T) {
	store := &fakeBackfillStore{count: 0}
	inserted, skipped := BackfillIssueWorktrees(context.Background(), store, "/definitely/not/here/symphony/wt", nil)
	if inserted != 0 || skipped != 0 {
		t.Errorf("expected no-op on missing workspace; got inserted=%d skipped=%d", inserted, skipped)
	}
}

// TestRepoOwnerFromThreadKey verifies the parser used by the daemon to
// build a `repo → owner` map from bot_threads.
func TestRepoOwnerFromThreadKey(t *testing.T) {
	cases := []struct {
		in        string
		wantOwner string
		wantRepo  string
		wantOK    bool
	}{
		{"rengotaku/symphony#42", "rengotaku", "symphony", true},
		{"owner/repo#1", "owner", "repo", true},
		{"missingnumber", "", "", false},
		{"#42", "", "", false},
		{"only/slash", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		o, r, ok := RepoOwnerFromThreadKey(tc.in)
		if o != tc.wantOwner || r != tc.wantRepo || ok != tc.wantOK {
			t.Errorf("RepoOwnerFromThreadKey(%q) = (%q,%q,%v); want (%q,%q,%v)",
				tc.in, o, r, ok, tc.wantOwner, tc.wantRepo, tc.wantOK)
		}
	}
}

// TestIssueBranchRE verifies the regex only matches the bot's canonical
// `feat/issue-<N>-<hash>` branch shape and skips unrelated branches so
// the backfill never seeds rows for human-authored topic branches.
func TestIssueBranchRE(t *testing.T) {
	matches := []string{
		"feat/issue-1-abcdef12",
		"feat/issue-274-0badc0de",
		"feat/issue-9999-abcdef01",
	}
	misses := []string{
		"feat/issue-",
		"feat/issue-1",
		"feat/issue-1-XYZ", // uppercase hash digits
		"issue/1-abcdef12", // wrong prefix
		"main",
		"feature/issue-1-abcdef12", // wrong prefix
	}
	for _, b := range matches {
		if !issueBranchRE.MatchString(b) {
			t.Errorf("issueBranchRE should match %q", b)
		}
	}
	for _, b := range misses {
		if issueBranchRE.MatchString(b) {
			t.Errorf("issueBranchRE should NOT match %q", b)
		}
	}
}
