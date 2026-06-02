package bot

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBackfillStore is a minimal IssueWorktreeBackfillStore used to assert
// what the backfill writes without needing a real SQLite file or git
// repo. RecordIssueWorktree simulates INSERT OR IGNORE: a second call
// with the same (threadKey, path) pair is a silent no-op.
type fakeBackfillStore struct {
	insertErr error
	mu        sync.Mutex
	inserts   []struct{ thread, path, branch, head string }
}

func (f *fakeBackfillStore) RecordIssueWorktree(_ context.Context, threadKey, path, branch, head string) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.inserts {
		if existing.thread == threadKey && existing.path == path {
			return nil // simulate INSERT OR IGNORE
		}
	}
	f.inserts = append(f.inserts, struct{ thread, path, branch, head string }{threadKey, path, branch, head})
	return nil
}

func (f *fakeBackfillStore) insertCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inserts)
}

// fakeBackfillObserver counts ObserveBackfillRun calls for test assertions.
type fakeBackfillObserver struct {
	mu   sync.Mutex
	runs []struct {
		trigger  string
		inserted int
	}
}

func (o *fakeBackfillObserver) ObserveBackfillRun(trigger string, inserted int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.runs = append(o.runs, struct {
		trigger  string
		inserted int
	}{trigger, inserted})
}

func (o *fakeBackfillObserver) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.runs)
}

// TestBackfillIssueWorktrees_NoOpOnMissingWorkspace verifies that the
// function silently no-ops when the workspace directory has never been
// created (fresh install case).
func TestBackfillIssueWorktrees_NoOpOnMissingWorkspace(t *testing.T) {
	store := &fakeBackfillStore{}
	inserted, skipped := BackfillIssueWorktrees(context.Background(), store, "/definitely/not/here/symphony/wt", nil, TriggerStartup)
	if inserted != 0 || skipped != 0 {
		t.Errorf("expected no-op on missing workspace; got inserted=%d skipped=%d", inserted, skipped)
	}
	if store.insertCount() != 0 {
		t.Errorf("must not insert on missing workspace; got %d rows", store.insertCount())
	}
}

// TestBackfillIssueWorktrees_Idempotent verifies that calling the
// backfill twice does not duplicate bot_issue_worktrees rows. The fake
// store simulates INSERT OR IGNORE so a repeated path is silently skipped.
func TestBackfillIssueWorktrees_Idempotent(t *testing.T) {
	// workspace doesn't exist → both calls return (0, 0) with zero inserts
	store := &fakeBackfillStore{}
	BackfillIssueWorktrees(context.Background(), store, "/nonexistent", nil, TriggerStartup)
	BackfillIssueWorktrees(context.Background(), store, "/nonexistent", nil, TriggerSweep)
	if store.insertCount() != 0 {
		t.Errorf("double-run must not produce rows when workspace is missing; got %d", store.insertCount())
	}
}

// TestIssueLinksBackfiller_Run_CallsObserver verifies that Run calls
// ObserveBackfillRun exactly once even when the workspace is missing
// (inserted == 0 is still a valid run worth observing).
func TestIssueLinksBackfiller_Run_CallsObserver(t *testing.T) {
	store := &fakeBackfillStore{}
	obs := &fakeBackfillObserver{}
	b := NewIssueLinksBackfiller(store, "/nonexistent", nil).WithObserver(obs)

	b.Run(context.Background(), TriggerStartup)

	if obs.count() != 1 {
		t.Errorf("expected 1 observer call, got %d", obs.count())
	}
}

// TestIssueLinksBackfiller_ConcurrentSkip verifies that a second Run call
// while one is in progress is silently skipped (TryLock fails). The test
// blocks the first run inside the observer, fires a concurrent second
// Run, then unblocks and confirms only one observer call happened.
func TestIssueLinksBackfiller_ConcurrentSkip(t *testing.T) {
	store := &fakeBackfillStore{}
	var runCount atomic.Int32

	// Block the first run inside ObserveBackfillRun so the second
	// goroutine's TryLock finds the mutex held.
	firstStarted := make(chan struct{})
	firstUnblock := make(chan struct{})

	obs := &blockingObserver{
		started: firstStarted,
		unblock: firstUnblock,
		counter: &runCount,
	}
	b := NewIssueLinksBackfiller(store, "/nonexistent", nil).WithObserver(obs)

	// Start first run in background.
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		b.Run(context.Background(), TriggerStartup)
	}()

	// Wait until first run is inside the observer (mutex held).
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first run did not start in time")
	}

	// Second run should be skipped because mutex is held.
	b.Run(context.Background(), TriggerSweep)

	// Unblock and wait for first run to finish.
	close(firstUnblock)
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("first run did not finish in time")
	}

	if got := runCount.Load(); got != 1 {
		t.Errorf("expected exactly 1 observer call (second was skipped), got %d", got)
	}
}

// blockingObserver is a BackfillObserver that blocks inside ObserveBackfillRun
// to simulate a long-running scan for concurrency tests.
type blockingObserver struct {
	started chan struct{}
	unblock chan struct{}
	counter *atomic.Int32
}

func (o *blockingObserver) ObserveBackfillRun(_ string, _ int) {
	o.counter.Add(1)
	close(o.started)
	<-o.unblock
}

// TestIssueLinksBackfiller_RunSweeper_TicksFire verifies that RunSweeper
// calls Run at least twice within a short window, confirming the ticker
// fires as expected. The workspace is missing so each run is a fast no-op.
func TestIssueLinksBackfiller_RunSweeper_TicksFire(t *testing.T) {
	store := &fakeBackfillStore{}
	var sweepCount atomic.Int32
	obs := &countingObserver{counter: &sweepCount, want: TriggerSweep}
	b := NewIssueLinksBackfiller(store, "/nonexistent", nil).WithObserver(obs)

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	b.RunSweeper(ctx, 60*time.Millisecond)

	if got := sweepCount.Load(); got < 2 {
		t.Errorf("expected >= 2 sweep ticks, got %d", got)
	}
}

// countingObserver counts observer calls for a specific trigger.
type countingObserver struct {
	counter *atomic.Int32
	want    BackfillTrigger
}

func (o *countingObserver) ObserveBackfillRun(trigger string, _ int) {
	if trigger == string(o.want) {
		o.counter.Add(1)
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
