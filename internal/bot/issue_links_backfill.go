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

	"symphony/internal/worktree"
)

// issueBranchRE matches the bot's unified worktree naming convention
// (`feat/issue-<N>-<hash>` from internal/worktree.AddIssueWorktree).
// Used by BackfillIssueWorktrees to skip ad-hoc branches and only seed
// rows whose path/branch pair belongs to a recognized issue worktree.
var issueBranchRE = regexp.MustCompile(`^feat/issue-(\d+)-[0-9a-f]+$`)

// IssueWorktreeBackfillStore is the subset of *metrics.Store
// BackfillIssueWorktrees needs to seed bot_issue_worktrees from the
// existing on-disk state. Wired as an interface so a future migration
// runner (or a unit test) can drop in a fake without standing up the
// full metrics package.
type IssueWorktreeBackfillStore interface {
	CountIssueWorktrees(ctx context.Context) (int, error)
	RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error
}

// RepoOwnerLookup answers "given a bare `repo` directory under the
// workspace, which `owner/repo` should we record it under?". The
// daemon implements this by consulting the bot_threads table (the
// canonical store of which repos symphony tracks) so the backfill
// can construct a correct ThreadKey without making a GitHub API call.
type RepoOwnerLookup func(ctx context.Context, repo string) (owner string, ok bool)

// BackfillIssueWorktrees seeds bot_issue_worktrees from the existing
// on-disk state when the table is empty (#274 D). Without the backfill,
// worktrees created before the schema change would never appear on the
// Issues detail page until they are recreated.
//
// The function is a no-op when:
//   - the workspace dir is missing (fresh install with no clones yet)
//   - the table already has rows (a previous run, or live writes from
//     WorktreeManager have already populated it)
//
// All errors are non-fatal so a quirky `<workspace>/<repo>/main` cannot
// block the daemon's startup; instead they are logged at WARN and
// counted in the returned summary.
func BackfillIssueWorktrees(ctx context.Context, store IssueWorktreeBackfillStore, workspaceDir string, ownerLookup RepoOwnerLookup) (inserted, skipped int) {
	if store == nil || workspaceDir == "" {
		return 0, 0
	}
	count, err := store.CountIssueWorktrees(ctx)
	if err != nil {
		slog.WarnContext(ctx, "issue worktree backfill: count failed",
			"event", "issue_worktree.backfill_count_failed",
			"err", err,
		)
		return 0, 0
	}
	if count > 0 {
		slog.DebugContext(ctx, "issue worktree backfill: table already populated",
			"event", "issue_worktree.backfill_skipped",
			"existing_rows", count,
		)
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
