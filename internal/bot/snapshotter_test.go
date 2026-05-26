package bot

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"symphony/internal/eventlog"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSnapshotter_BaselineSkipsDeltas verifies the first tick records the
// full enumeration but does NOT emit synthetic "added" deltas (a cold
// boot's first scan would otherwise mark every existing worktree as
// "added", which is noise — the operator wants to see real changes).
func TestSnapshotter_BaselineSkipsDeltas(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "workspace")
	logger := newTestLogger(t, tmp)

	setupRepo(t, workspaceDir, "myrepo",
		[]string{"myrepo--feat-issue-1-aaa", "myrepo--feat-issue-2-bbb"},
		[]string{"myrepo--feat-issue-1-aaa", "myrepo--feat-issue-2-bbb"},
	)

	snap := NewWorktreeSnapshotter(workspaceDir, logger, 50)
	snap.tick(context.Background())

	lines := readSnapshotJSONL(t, logger.Root())
	require.Len(t, lines, 1)
	assert.Equal(t, "worktree.snapshot", lines[0].Event)
	assert.Equal(t, "myrepo", lines[0].Repo)
	assert.Equal(t, []string{"myrepo--feat-issue-1-aaa", "myrepo--feat-issue-2-bbb"}, lines[0].Metadata)
	assert.Equal(t, []string{"myrepo--feat-issue-1-aaa", "myrepo--feat-issue-2-bbb"}, lines[0].WorkingDirs)
	assert.Empty(t, lines[0].DeltaAddedMeta, "baseline tick must not emit synthetic added deltas")
	assert.Empty(t, lines[0].DeltaRemovedMeta)
	assert.Empty(t, lines[0].DeltaAddedWorking)
	assert.Empty(t, lines[0].DeltaRemovedWorking)
}

// TestSnapshotter_DeltaDetectsOrphan is the load-bearing test for #154
// Layer 0: after a metadata dir is removed but the working dir lingers,
// the second tick must surface that mismatch as
// delta_removed_metadata while delta_*_working stays empty. That diff is
// what lets a post-mortem `jq` query pinpoint the 5-min window an
// orphan was born.
func TestSnapshotter_DeltaDetectsOrphan(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "workspace")
	logger := newTestLogger(t, tmp)

	setupRepo(t, workspaceDir, "r",
		[]string{"r--feat-issue-7-aaa"},
		[]string{"r--feat-issue-7-aaa"},
	)

	snap := NewWorktreeSnapshotter(workspaceDir, logger, 50)
	snap.tick(context.Background()) // baseline

	// Remove metadata but keep working dir → orphan.
	require.NoError(t, os.RemoveAll(filepath.Join(workspaceDir, "r", "main", ".git", "worktrees", "r--feat-issue-7-aaa")))

	snap.tick(context.Background())

	lines := readSnapshotJSONL(t, logger.Root())
	require.Len(t, lines, 2)
	assert.Empty(t, lines[1].Metadata, "after removal, metadata enumeration must be empty")
	assert.Equal(t, []string{"r--feat-issue-7-aaa"}, lines[1].WorkingDirs, "working dir lingers → orphan")
	assert.Equal(t, []string{"r--feat-issue-7-aaa"}, lines[1].DeltaRemovedMeta)
	assert.Empty(t, lines[1].DeltaAddedMeta)
	assert.Empty(t, lines[1].DeltaRemovedWorking)
	assert.Empty(t, lines[1].DeltaAddedWorking)
}

// TestSnapshotter_HandlesMissingWorkspaceDir verifies a transient
// workspace-dir absence (e.g. mount blip) does not panic and does not
// write a partial line. The goroutine must keep running.
func TestSnapshotter_HandlesMissingWorkspaceDir(t *testing.T) {
	tmp := t.TempDir()
	missing := filepath.Join(tmp, "does-not-exist")
	logger := newTestLogger(t, tmp)

	snap := NewWorktreeSnapshotter(missing, logger, 50)
	require.NotPanics(t, func() { snap.tick(context.Background()) })

	lines := readSnapshotJSONL(t, logger.Root())
	assert.Empty(t, lines, "no line should be written when workspace dir is missing")
}

// TestSnapshotter_MultipleRepos checks that each repo gets one line per
// tick and that one repo's delta does not leak into another's.
func TestSnapshotter_MultipleRepos(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "workspace")
	logger := newTestLogger(t, tmp)

	setupRepo(t, workspaceDir, "a", []string{"a--feat-issue-1-aaa"}, []string{"a--feat-issue-1-aaa"})
	setupRepo(t, workspaceDir, "b", []string{"b--feat-issue-2-bbb"}, []string{"b--feat-issue-2-bbb"})

	snap := NewWorktreeSnapshotter(workspaceDir, logger, 50)
	snap.tick(context.Background())

	lines := readSnapshotJSONL(t, logger.Root())
	require.Len(t, lines, 2)
	repos := []string{lines[0].Repo, lines[1].Repo}
	sort.Strings(repos)
	assert.Equal(t, []string{"a", "b"}, repos)
}

// TestSnapshotter_ExcludesArchivedWorkingDirs verifies #317: archived
// worktrees (`*_archive_*`) must not be reported in WorkingDirs so the
// delta_*_working signal stays aligned with what an operator means by
// "currently active worktree". Archives left from `/retry force` would
// otherwise pollute every snapshot until the user manually deletes them.
func TestSnapshotter_ExcludesArchivedWorkingDirs(t *testing.T) {
	tmp := t.TempDir()
	workspaceDir := filepath.Join(tmp, "workspace")
	logger := newTestLogger(t, tmp)

	setupRepo(t, workspaceDir, "myrepo",
		[]string{"myrepo--feat-issue-1-aaa"},
		[]string{
			"myrepo--feat-issue-1-aaa",
			"myrepo--feat-issue-1-aaa_archive_dirty_qa_1700000000",
			"myrepo--feat-issue-2-bbb_archive_qa_1700000001",
		},
	)

	snap := NewWorktreeSnapshotter(workspaceDir, logger, 50)
	snap.tick(context.Background())

	lines := readSnapshotJSONL(t, logger.Root())
	require.Len(t, lines, 1)
	assert.Equal(t, []string{"myrepo--feat-issue-1-aaa"}, lines[0].WorkingDirs,
		"archived dirs must be excluded from WorkingDirs")
}

// TestDiffStrings exercises the inner merge against a few representative
// cases so a regression in the merge does not silently corrupt deltas.
func TestDiffStrings(t *testing.T) {
	cases := []struct {
		name    string
		prev    []string
		curr    []string
		wantAdd []string
		wantRm  []string
	}{
		{"both empty", nil, nil, nil, nil},
		{"only add", []string{}, []string{"a", "b"}, []string{"a", "b"}, nil},
		{"only remove", []string{"a", "b"}, []string{}, nil, []string{"a", "b"}},
		{"interleaved", []string{"a", "c", "e"}, []string{"b", "c", "d"}, []string{"b", "d"}, []string{"a", "e"}},
		{"identical", []string{"a", "b"}, []string{"a", "b"}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotAdd, gotRm := diffStrings(tc.prev, tc.curr)
			assert.Equal(t, tc.wantAdd, gotAdd)
			assert.Equal(t, tc.wantRm, gotRm)
		})
	}
}

// setupRepo fabricates `<workspace>/<repo>/main/.git/worktrees/<name>/`
// metadata directories and `<workspace>/<repo>/<name>/` working dirs so
// scanRepo's enumeration has something to find. The names parallel the
// production worktree layout (issue #154).
func setupRepo(t *testing.T, workspaceDir, repo string, metadata, working []string) {
	t.Helper()
	for _, name := range metadata {
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceDir, repo, "main", ".git", "worktrees", name), 0o700))
	}
	for _, name := range working {
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceDir, repo, name), 0o700))
	}
}

// newTestLogger wires an eventlog.Log against a tmp dir for snapshotter
// tests. The deferred Close keeps the underlying persistlog Writer alive
// for the test scope; tests assert by reading the files back from disk
// instead of going through the eventlog reader.
func newTestLogger(t *testing.T, tmp string) *eventlog.Log {
	t.Helper()
	root := filepath.Join(tmp, "logs")
	l, err := eventlog.NewLog(root)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// readSnapshotJSONL reads every YYYY-MM-DD.jsonl under <root>/worktree-snapshots/
// in lexical (chronological) order and decodes each line as a snapshotLine.
// The snapshotter writes today's tick to a file named by UTC date, but tests
// don't rely on the date — they only assert the line count and content.
func readSnapshotJSONL(t *testing.T, root string) []snapshotLine {
	t.Helper()
	dir := filepath.Join(root, eventlog.CategoryWorktreeSnapshots)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".jsonl" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []snapshotLine
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		require.NoError(t, err)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var line snapshotLine
			require.NoError(t, json.Unmarshal(sc.Bytes(), &line))
			out = append(out, line)
		}
		require.NoError(t, sc.Err())
		_ = f.Close()
	}
	return out
}
