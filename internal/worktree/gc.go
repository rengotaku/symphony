package worktree

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"symphony/internal/githubapi"
	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

// GCScanner scans active worktrees and removes those whose associated issue is
// closed (and whose linked PR, if any, is merged). Decision Log refs: #1–#13.
type GCScanner struct {
	store        *metrics.Store
	issueClient  githubapi.IssueStateClient
	prClient     githubapi.PRStateClient
	sysRec       *sysevent.Recorder
	workspaceDir string
	git          gcGitRunner
}

// gcGitRunner abstracts the git shell calls so tests can inject a fake.
type gcGitRunner interface {
	worktreeRemove(ctx context.Context, mainDir, path string) error
	branchDelete(ctx context.Context, mainDir, branch string) error
}

type realGCGitRunner struct{}

func (realGCGitRunner) worktreeRemove(ctx context.Context, mainDir, path string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", mainDir, "worktree", "remove", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (realGCGitRunner) branchDelete(ctx context.Context, mainDir, branch string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", mainDir, "branch", "-d", branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git branch -d %s: %w: %s", branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// NewGCScanner constructs a GCScanner. sysRec may be nil (no-op recording).
func NewGCScanner(
	store *metrics.Store,
	issueClient githubapi.IssueStateClient,
	prClient githubapi.PRStateClient,
	sysRec *sysevent.Recorder,
	workspaceDir string,
) *GCScanner {
	return &GCScanner{
		store:        store,
		issueClient:  issueClient,
		prClient:     prClient,
		sysRec:       sysRec,
		workspaceDir: workspaceDir,
		git:          realGCGitRunner{},
	}
}

// RunWorktreeGCOnce performs one full GC scan cycle using scanner. When
// dryRun is true no filesystem changes are made; candidates that would be
// removed are instead recorded as worktree.gc_skipped (reason: dry_run).
//
// This is the public hook used by the daemon periodic task and by Web UI
// triggered one-shot runs (sub-issue C).
func RunWorktreeGCOnce(ctx context.Context, scanner *GCScanner, dryRun bool) error {
	return scanner.run(ctx, dryRun)
}

func (s *GCScanner) run(ctx context.Context, dryRun bool) error {
	candidates, err := s.store.ListGCCandidates(ctx)
	if err != nil {
		return fmt.Errorf("gc: list candidates: %w", err)
	}

	slog.InfoContext(ctx, "worktree gc scan",
		"candidates", len(candidates),
		"dry_run", dryRun,
	)

	for _, c := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.processCandidate(ctx, c, dryRun)
	}
	return nil
}

// gc skip reason strings stored in attrs.
const (
	gcReasonDryRun           = "dry_run"
	gcReasonManual           = "manual"
	gcReasonUnknownCreatedBy = "unknown_created_by"
	gcReasonIssueOpen        = "issue_open"
	gcReasonPRNotMerged      = "pr_not_merged"
)

func (s *GCScanner) processCandidate(ctx context.Context, c metrics.GCCandidate, dryRun bool) {
	owner, repo, issueNumber, err := parseGCThreadKey(c.ThreadKey)
	if err != nil {
		slog.WarnContext(ctx, "gc: invalid thread_key, skipping",
			"thread_key", c.ThreadKey, "err", err)
		return
	}
	targetNumber := int64(issueNumber)
	nameWithOwner := owner + "/" + repo

	// Verify path exists on disk.
	if _, statErr := os.Stat(c.Path); os.IsNotExist(statErr) {
		// Path was removed outside GC (e.g. manual rm). Soft-delete the DB row.
		slog.InfoContext(ctx, "gc: path already absent, soft-deleting DB row",
			"path", c.Path, "thread", c.ThreadKey)
		if markErr := s.store.MarkIssueWorktreeRemoved(ctx, c.ThreadKey, c.Path); markErr != nil {
			slog.WarnContext(ctx, "gc: mark removed failed", "path", c.Path, "err", markErr)
		}
		return
	} else if statErr != nil {
		slog.WarnContext(ctx, "gc: stat error, skipping", "path", c.Path, "err", statErr)
		s.recordSkip(ctx, nameWithOwner, &targetNumber,
			fmt.Sprintf("error: %v", statErr), "")
		return
	}

	// Honour created_by — only daemon-created worktrees are eligible.
	createdBy := ReadWorktreeMeta(c.Path)
	switch createdBy {
	case "daemon":
		// eligible for GC
	case "manual":
		slog.InfoContext(ctx, "gc: skipping manual worktree",
			"path", c.Path, "thread", c.ThreadKey)
		s.recordSkip(ctx, nameWithOwner, &targetNumber, gcReasonManual, "")
		return
	default:
		// Future or unknown created_by values: skip conservatively (#641 DoD).
		slog.WarnContext(ctx, "gc: unknown created_by, skipping conservatively",
			"path", c.Path, "created_by", createdBy, "thread", c.ThreadKey)
		s.recordSkip(ctx, nameWithOwner, &targetNumber, gcReasonUnknownCreatedBy, createdBy)
		return
	}

	// Check issue state via GitHub API.
	issueState, err := s.issueClient.GetIssueState(ctx, owner, repo, issueNumber)
	if err != nil {
		slog.WarnContext(ctx, "gc: issue state check failed, skipping",
			"thread", c.ThreadKey, "err", err)
		s.recordSkip(ctx, nameWithOwner, &targetNumber,
			fmt.Sprintf("error: %v", err), "")
		return
	}
	if issueState != githubapi.IssueClosed {
		slog.DebugContext(ctx, "gc: issue not closed, skipping", "thread", c.ThreadKey)
		// Not a candidate yet; don't record a skip event for open-issue noise.
		return
	}

	// Check PR state when a PR is linked (Decision Log #6: API 都度照会).
	if c.PRNumber > 0 {
		prState, prErr := s.prClient.GetPRState(ctx, owner, repo, c.PRNumber)
		if prErr != nil {
			slog.WarnContext(ctx, "gc: PR state check failed, skipping",
				"thread", c.ThreadKey, "pr", c.PRNumber, "err", prErr)
			s.recordSkip(ctx, nameWithOwner, &targetNumber,
				fmt.Sprintf("error: %v", prErr),
				fmt.Sprintf("pr#%d", c.PRNumber))
			return
		}
		if prState != githubapi.Merged {
			slog.DebugContext(ctx, "gc: PR not merged, skipping",
				"thread", c.ThreadKey, "pr", c.PRNumber, "state", prState)
			s.recordSkip(ctx, nameWithOwner, &targetNumber,
				gcReasonPRNotMerged,
				fmt.Sprintf("pr#%d state=%s", c.PRNumber, prState))
			return
		}
	}

	// Candidate confirmed: issue closed (and PR merged if one exists).
	if dryRun {
		slog.InfoContext(ctx, "gc: dry-run — would remove worktree",
			"path", c.Path, "branch", c.Branch, "thread", c.ThreadKey)
		s.recordSkip(ctx, nameWithOwner, &targetNumber, gcReasonDryRun, "")
		return
	}

	s.removeWorktree(ctx, c, owner, repo, nameWithOwner, &targetNumber)
}

func (s *GCScanner) removeWorktree(
	ctx context.Context,
	c metrics.GCCandidate,
	owner, repo, nameWithOwner string,
	targetNumber *int64,
) {
	// Serialise against concurrent AddIssueWorktree / prune / archive ops.
	repoKey := owner + "/" + repo
	unlock := defaultLocks.lock(repoKey)
	defer unlock()

	start := time.Now()
	mainDir := filepath.Join(s.workspaceDir, repo, "main")

	// Remove the git worktree (no --force per Decision Log #4).
	if err := s.git.worktreeRemove(ctx, mainDir, c.Path); err != nil {
		slog.WarnContext(ctx, "gc: git worktree remove failed, skipping",
			"path", c.Path, "err", err)
		s.recordSkip(ctx, nameWithOwner, targetNumber,
			fmt.Sprintf("error: %v", err), "")
		return
	}

	// Delete the local branch (git branch -d, not -D per Decision Log #10).
	// A failure is logged but does not abort; the worktree is already gone.
	if err := s.git.branchDelete(ctx, mainDir, c.Branch); err != nil {
		slog.WarnContext(ctx, "gc: git branch -d failed; branch may remain",
			"branch", c.Branch, "err", err)
	}

	// Soft-delete the DB row via the canonical path (no direct UPDATE).
	if err := s.store.MarkIssueWorktreeRemoved(ctx, c.ThreadKey, c.Path); err != nil {
		slog.WarnContext(ctx, "gc: MarkIssueWorktreeRemoved failed",
			"path", c.Path, "err", err)
	}

	durMs := time.Since(start).Milliseconds()
	attrs := fmt.Sprintf(`{"path":%q,"branch":%q}`, c.Path, c.Branch)
	s.sysRec.RecordOK(ctx,
		sysevent.OpWorktreeGCRemoved, sysevent.ScopeDaemon,
		nameWithOwner, targetNumber, durMs, attrs)

	slog.InfoContext(ctx, "gc: worktree removed",
		"path", c.Path, "branch", c.Branch, "thread", c.ThreadKey)
}

func (s *GCScanner) recordSkip(
	ctx context.Context,
	nameWithOwner string,
	targetNumber *int64,
	reason, detail string,
) {
	var attrs string
	if detail != "" {
		attrs = fmt.Sprintf(`{"reason":%q,"detail":%q}`, reason, detail)
	} else {
		attrs = fmt.Sprintf(`{"reason":%q}`, reason)
	}
	s.sysRec.RecordOK(ctx,
		sysevent.OpWorktreeGCSkipped, sysevent.ScopeDaemon,
		nameWithOwner, targetNumber, 0, attrs)
}

// parseGCThreadKey splits a thread_key of the form "owner/repo#number" into
// its component parts.
func parseGCThreadKey(threadKey string) (owner, repo string, issueNumber int, err error) {
	hashIdx := strings.LastIndex(threadKey, "#")
	if hashIdx < 0 {
		return "", "", 0, fmt.Errorf("invalid thread_key %q: missing '#'", threadKey)
	}
	n, parseErr := strconv.Atoi(threadKey[hashIdx+1:])
	if parseErr != nil {
		return "", "", 0, fmt.Errorf("invalid thread_key %q: %w", threadKey, parseErr)
	}
	nameWithOwner := threadKey[:hashIdx]
	slashIdx := strings.IndexByte(nameWithOwner, '/')
	if slashIdx < 0 {
		return "", "", 0, fmt.Errorf("invalid thread_key %q: missing '/'", threadKey)
	}
	return nameWithOwner[:slashIdx], nameWithOwner[slashIdx+1:], n, nil
}
