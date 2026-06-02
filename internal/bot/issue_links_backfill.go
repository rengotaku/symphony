package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"symphony/internal/worktree"
)

// issueBranchRE matches the bot's unified worktree naming convention
// (`feat/issue-<N>-<hash>` from internal/worktree.AddIssueWorktree).
// Used by BackfillIssueWorktrees to skip ad-hoc branches and only seed
// rows whose path/branch pair belongs to a recognized issue worktree.
var issueBranchRE = regexp.MustCompile(`^feat/issue-(\d+)-[0-9a-f]+$`)

// BackfillTrigger identifies which code path invoked the backfill.
type BackfillTrigger string

const (
	// TriggerStartup is the daemon-startup one-shot backfill.
	TriggerStartup BackfillTrigger = "startup"
	// TriggerRunner fires immediately after a PhaseImpl runner.Run completes.
	TriggerRunner BackfillTrigger = "runner"
	// TriggerSweep fires on the periodic hourly sweep ticker.
	TriggerSweep BackfillTrigger = "sweep"
)

// IssueWorktreeBackfillStore is the subset of *metrics.Store
// BackfillIssueWorktrees needs to seed bot_issue_worktrees from the
// existing on-disk state. Wired as an interface so a future migration
// runner (or a unit test) can drop in a fake without standing up the
// full metrics package.
type IssueWorktreeBackfillStore interface {
	RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error
}

// RepoOwnerLookup answers "given a bare `repo` directory under the
// workspace, which `owner/repo` should we record it under?". The
// daemon implements this by consulting the bot_threads table (the
// canonical store of which repos symphony tracks) so the backfill
// can construct a correct ThreadKey without making a GitHub API call.
type RepoOwnerLookup func(ctx context.Context, repo string) (owner string, ok bool)

// BackfillObserver records backfill run outcomes for observability.
// nil is a no-op; use it to wire Prometheus counters or test spies.
type BackfillObserver interface {
	ObserveBackfillRun(trigger string, inserted int)
}

// IssueLinksBackfiller manages recurring issue-worktree backfills and
// ensures only one scan runs at a time via an internal mutex.
// Construct with NewIssueLinksBackfiller.
type IssueLinksBackfiller struct {
	store        IssueWorktreeBackfillStore
	workspaceDir string
	ownerLookup  RepoOwnerLookup
	observer     BackfillObserver
	mu           sync.Mutex
}

// NewIssueLinksBackfiller creates a new IssueLinksBackfiller.
func NewIssueLinksBackfiller(store IssueWorktreeBackfillStore, workspaceDir string, ownerLookup RepoOwnerLookup) *IssueLinksBackfiller {
	return &IssueLinksBackfiller{
		store:        store,
		workspaceDir: workspaceDir,
		ownerLookup:  ownerLookup,
	}
}

// WithObserver wires an observability backend for metrics recording.
func (b *IssueLinksBackfiller) WithObserver(obs BackfillObserver) *IssueLinksBackfiller {
	b.observer = obs
	return b
}

// Run executes one backfill scan under mutex. If another invocation is
// already running, Run returns immediately without blocking — the in-
// progress scan covers any worktrees that appeared during the wait.
func (b *IssueLinksBackfiller) Run(ctx context.Context, trigger BackfillTrigger) {
	if !b.mu.TryLock() {
		slog.DebugContext(ctx, "issue worktree backfill: skipped (already running)",
			"event", "issue_worktree.backfill_concurrent_skip",
			"trigger", trigger,
		)
		return
	}
	defer b.mu.Unlock()

	inserted, skipped := BackfillIssueWorktrees(ctx, b.store, b.workspaceDir, b.ownerLookup, trigger)
	if b.observer != nil {
		b.observer.ObserveBackfillRun(string(trigger), inserted)
	}
	_ = skipped
}

// RunSweeper blocks until ctx is cancelled, calling Run every interval
// with TriggerSweep. The first tick waits a full interval; the startup
// backfill covers the initial state so no immediate fire is needed.
// Intended to be launched in a goroutine from cmd/daemon.go.
func (b *IssueLinksBackfiller) RunSweeper(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.Run(ctx, TriggerSweep)
		}
	}
}

// BackfillIssueWorktrees seeds bot_issue_worktrees from the existing
// on-disk state. It is idempotent: RecordIssueWorktree uses INSERT OR
// IGNORE so re-scanning an already-recorded path is a no-op.
//
// The function is a no-op when:
//   - the workspace dir is missing (fresh install with no clones yet)
//   - store or workspaceDir is empty
//
// All errors are non-fatal so a quirky `<workspace>/<repo>/main` cannot
// block the caller; they are logged at WARN and counted in skipped.
func BackfillIssueWorktrees(ctx context.Context, store IssueWorktreeBackfillStore, workspaceDir string, ownerLookup RepoOwnerLookup, trigger BackfillTrigger) (inserted, skipped int) {
	if store == nil || workspaceDir == "" {
		return 0, 0
	}

	entries, err := os.ReadDir(workspaceDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0
		}
		slog.WarnContext(ctx, "issue worktree backfill: workspace read failed",
			"event", "issue_worktree.backfill_readdir_failed",
			"workspace", workspaceDir,
			"err", err,
		)
		return 0, 0
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		repo := entry.Name()
		mainDir := filepath.Join(workspaceDir, repo, "main")
		if _, statErr := os.Stat(filepath.Join(mainDir, ".git")); statErr != nil {
			continue
		}
		owner := ""
		if ownerLookup != nil {
			if o, ok := ownerLookup(ctx, repo); ok {
				owner = o
			}
		}
		if owner == "" {
			slog.DebugContext(ctx, "issue worktree backfill: owner unknown, skip",
				"event", "issue_worktree.backfill_owner_unknown",
				"repo", repo,
			)
			continue
		}
		infos, listErr := worktree.List(ctx, mainDir)
		if listErr != nil {
			slog.WarnContext(ctx, "issue worktree backfill: list failed",
				"event", "issue_worktree.backfill_list_failed",
				"repo", repo,
				"err", listErr,
			)
			continue
		}
		for _, info := range infos {
			m := issueBranchRE.FindStringSubmatch(info.Branch)
			if m == nil {
				skipped++
				continue
			}
			num, _ := strconv.Atoi(m[1])
			if num <= 0 {
				skipped++
				continue
			}
			threadKey := fmt.Sprintf("%s/%s#%d", owner, repo, num)
			if recErr := store.RecordIssueWorktree(ctx, threadKey, info.Path, info.Branch, info.Head); recErr != nil {
				slog.WarnContext(ctx, "issue worktree backfill: insert failed",
					"event", "issue_worktree.backfill_insert_failed",
					"thread", threadKey,
					"path", info.Path,
					"err", recErr,
				)
				continue
			}
			inserted++
		}
	}

	slog.InfoContext(ctx, "issue worktree backfill complete",
		"event", "issue_worktree.backfill_done",
		"trigger", trigger,
		"inserted", inserted,
		"skipped", skipped,
	)
	return inserted, skipped
}

// RepoOwnerFromThreadKey extracts the owner ("rengotaku") and repo
// ("symphony") from a canonical ThreadKey string ("rengotaku/symphony#42").
// Used by daemon.go to build a RepoOwnerLookup that resolves "repo" to
// "owner" from a single bot_threads scan.
func RepoOwnerFromThreadKey(s string) (owner, repo string, ok bool) {
	repoPart, _, found := strings.Cut(s, "#")
	if !found {
		return "", "", false
	}
	o, r, found := strings.Cut(repoPart, "/")
	if !found || o == "" || r == "" {
		return "", "", false
	}
	return o, r, true
}
