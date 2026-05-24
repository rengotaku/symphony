package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"symphony/internal/worktree"
)

// WorktreeSnapshotter walks <workspaceDir>/<repo>/main/.git/worktrees/
// (metadata) and <workspaceDir>/<repo>/<repo>--feat-issue-*/ (working
// dirs) on a fixed interval and appends one JSONL line per repo per tick
// to logFile. It also emits a `worktree.snapshot` slog event so the
// journalctl-based timeline includes snapshot diffs.
//
// This is Layer 0 of issue #154's orphan diagnostic plan: it lets a
// future "when did this worktree disappear?" question be answered with
// a 5-minute resolution without standing up inotify/fanotify/auditd.
type WorktreeSnapshotter struct {
	workspaceDir string
	logFile      string
	interval     time.Duration

	prev map[string]repoSnapshot // keyed by repo name
}

// repoSnapshot is one repo's metadata and working-dir enumeration at a
// single tick. Both slices are sorted ascending so JSONL diffs across
// ticks are deterministic.
type repoSnapshot struct {
	Metadata    []string
	WorkingDirs []string
}

// snapshotLine is the JSONL schema written to disk. Field names match
// the spec in issue #154's tasks comment so `jq` queries documented
// there work unchanged.
type snapshotLine struct {
	TS                  string   `json:"ts"`
	Event               string   `json:"event"`
	Repo                string   `json:"repo"`
	Metadata            []string `json:"metadata"`
	WorkingDirs         []string `json:"working_dirs"`
	DeltaAddedMeta      []string `json:"delta_added_metadata"`
	DeltaRemovedMeta    []string `json:"delta_removed_metadata"`
	DeltaAddedWorking   []string `json:"delta_added_working"`
	DeltaRemovedWorking []string `json:"delta_removed_working"`
}

// NewWorktreeSnapshotter wires a snapshotter against the given workspace
// root and JSONL output file. Pass `~/.config/symphony/logs/worktree-snapshots.jsonl`
// in production and a t.TempDir() path in tests. interval is exact across
// ticks; the first snapshot fires immediately so a long interval does not
// leave a daemon running for minutes without a baseline.
func NewWorktreeSnapshotter(workspaceDir, logFile string, interval time.Duration) *WorktreeSnapshotter {
	return &WorktreeSnapshotter{
		workspaceDir: workspaceDir,
		logFile:      logFile,
		interval:     interval,
		prev:         make(map[string]repoSnapshot),
	}
}

// Run loops until ctx is cancelled. It returns nil on graceful shutdown;
// per-tick failures (filesystem unavailable, file open errors) log WARN
// and do not abort the loop so a transient FUSE hiccup or rotated logs
// do not silently disable observability.
func (s *WorktreeSnapshotter) Run(ctx context.Context) error {
	if s.interval <= 0 {
		return fmt.Errorf("worktree snapshotter: invalid interval %s", s.interval)
	}
	if err := os.MkdirAll(filepath.Dir(s.logFile), 0o700); err != nil {
		return fmt.Errorf("worktree snapshotter: mkdir log dir: %w", err)
	}
	s.tick(ctx)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *WorktreeSnapshotter) tick(ctx context.Context) {
	entries, err := os.ReadDir(s.workspaceDir)
	if err != nil {
		slog.WarnContext(ctx, "worktree snapshotter: read workspace failed",
			"event", "worktree.snapshot.error",
			"workspace_dir", s.workspaceDir,
			"err", err,
		)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		repo := e.Name()
		snap := s.scanRepo(repo)
		prev, hasPrev := s.prev[repo]
		addedMeta, removedMeta := diffStrings(prev.Metadata, snap.Metadata)
		addedWD, removedWD := diffStrings(prev.WorkingDirs, snap.WorkingDirs)
		s.prev[repo] = snap

		// Skip the very first tick's deltas — a baseline diff against an
		// empty prior is not informative ("everything is new" creates
		// noisy alerts the first time the daemon starts up after a long
		// downtime). Subsequent ticks compute real deltas.
		if !hasPrev {
			addedMeta = nil
			removedMeta = nil
			addedWD = nil
			removedWD = nil
		}

		line := snapshotLine{
			TS:                  now,
			Event:               "worktree.snapshot",
			Repo:                repo,
			Metadata:            snap.Metadata,
			WorkingDirs:         snap.WorkingDirs,
			DeltaAddedMeta:      addedMeta,
			DeltaRemovedMeta:    removedMeta,
			DeltaAddedWorking:   addedWD,
			DeltaRemovedWorking: removedWD,
		}
		s.writeLine(ctx, line)
		slog.InfoContext(ctx, "worktree snapshot",
			"event", "worktree.snapshot",
			"repo", repo,
			"metadata_count", len(snap.Metadata),
			"working_count", len(snap.WorkingDirs),
			"delta_added", len(addedMeta)+len(addedWD),
			"delta_removed", len(removedMeta)+len(removedWD),
		)
	}
}

// scanRepo enumerates the metadata dirs and working dirs for one repo.
// Errors at this layer are treated as "nothing here" because (a) a repo
// without a main worktree is valid (it hasn't been cloned yet) and (b)
// glob errors only fire on malformed patterns, which we control.
func (s *WorktreeSnapshotter) scanRepo(repo string) repoSnapshot {
	out := repoSnapshot{}
	mdDir := filepath.Join(s.workspaceDir, repo, "main", ".git", "worktrees")
	if mdEntries, err := os.ReadDir(mdDir); err == nil {
		for _, e := range mdEntries {
			if e.IsDir() {
				out.Metadata = append(out.Metadata, e.Name())
			}
		}
	}
	wdPattern := filepath.Join(s.workspaceDir, repo, repo+"--feat-issue-*")
	if matches, err := filepath.Glob(wdPattern); err == nil {
		for _, p := range matches {
			// #317: archived worktrees are intentional rename targets,
			// not live working dirs, so excluding them keeps the
			// snapshot's delta_*_working signal aligned with what an
			// operator means by "currently active worktree".
			if worktree.IsArchivedWorktreePath(p) {
				continue
			}
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				out.WorkingDirs = append(out.WorkingDirs, filepath.Base(p))
			}
		}
	}
	sort.Strings(out.Metadata)
	sort.Strings(out.WorkingDirs)
	return out
}

func (s *WorktreeSnapshotter) writeLine(ctx context.Context, line snapshotLine) {
	// MkdirAll defends against external log rotation that removes the
	// parent directory between ticks, and lets unit tests call tick()
	// directly without going through Run() for setup.
	if err := os.MkdirAll(filepath.Dir(s.logFile), 0o700); err != nil {
		slog.WarnContext(ctx, "worktree snapshotter: mkdir log dir failed",
			"event", "worktree.snapshot.error",
			"dir", filepath.Dir(s.logFile),
			"err", err,
		)
		return
	}
	f, err := os.OpenFile(s.logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		slog.WarnContext(ctx, "worktree snapshotter: open log failed",
			"event", "worktree.snapshot.error",
			"file", s.logFile,
			"err", err,
		)
		return
	}
	defer func() { _ = f.Close() }()
	if err := json.NewEncoder(f).Encode(line); err != nil {
		slog.WarnContext(ctx, "worktree snapshotter: encode failed",
			"event", "worktree.snapshot.error",
			"file", s.logFile,
			"err", err,
		)
	}
}

// diffStrings returns elements present only in curr (added) and only in
// prev (removed). Both inputs must be sorted; the helper relies on that
// for an O(n+m) merge rather than an O(n*m) set diff.
func diffStrings(prev, curr []string) (added, removed []string) {
	i, j := 0, 0
	for i < len(prev) && j < len(curr) {
		switch {
		case prev[i] < curr[j]:
			removed = append(removed, prev[i])
			i++
		case prev[i] > curr[j]:
			added = append(added, curr[j])
			j++
		default:
			i++
			j++
		}
	}
	if i < len(prev) {
		removed = append(removed, prev[i:]...)
	}
	if j < len(curr) {
		added = append(added, curr[j:]...)
	}
	return added, removed
}
