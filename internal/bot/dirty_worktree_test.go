package bot

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTruncateDiffStat_BelowOrEqualThreshold(t *testing.T) {
	body := "a\nb\nc"
	got := truncateDiffStat(body, 5)
	assert.Equal(t, body, got, "must return body unchanged when line count is within the cap")
}

func TestTruncateDiffStat_ExactlyAtThreshold(t *testing.T) {
	body := "a\nb\nc\nd"
	got := truncateDiffStat(body, 4)
	assert.Equal(t, body, got, "must not insert the omitted-placeholder when the count exactly equals the cap")
}

func TestTruncateDiffStat_OverThreshold(t *testing.T) {
	lines := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		lines = append(lines, fmt.Sprintf("line-%d", i))
	}
	body := strings.Join(lines, "\n")

	got := truncateDiffStat(body, 5)

	gotLines := strings.Split(got, "\n")
	require.Len(t, gotLines, 6, "5 kept lines + 1 omitted-placeholder")
	assert.Equal(t, "line-0", gotLines[0])
	assert.Equal(t, "line-4", gotLines[4])
	assert.Equal(t, "(... 25 lines omitted)", gotLines[5])
}

func TestBuildDirtyWorktreeFooter_EmptyStatYieldsUntrackedPlaceholder(t *testing.T) {
	got := buildDirtyWorktreeFooter("")
	assert.Contains(t, got, "<details><summary>⚠️ worktree に未コミットの編集が残っています")
	assert.Contains(t, got, "untracked file のみ", "empty stat must fall through to the untracked-only hint")
	assert.True(t, strings.HasPrefix(got, "\n\n---\n"), "footer must start with the markdown separator so it slots after reply body")
	assert.True(t, strings.HasSuffix(got, "</details>"), "footer must close the details block")
}

func TestBuildDirtyWorktreeFooter_NonEmptyStat(t *testing.T) {
	stat := " foo.go | 3 +++\n bar.go | 1 +\n 2 files changed, 4 insertions(+)"
	got := buildDirtyWorktreeFooter(stat)
	assert.Contains(t, got, "foo.go | 3 +++")
	assert.Contains(t, got, "2 files changed, 4 insertions(+)")
	assert.NotContains(t, got, "untracked file のみ", "non-empty stat must not pick the placeholder branch")
}

func TestBuildDirtyWorktreeFooter_TruncatesLongStat(t *testing.T) {
	lines := make([]string, 0, dirtyWorktreeFooterMaxLines+10)
	for i := 0; i < dirtyWorktreeFooterMaxLines+10; i++ {
		lines = append(lines, fmt.Sprintf(" file-%d.go | 1 +", i))
	}
	stat := strings.Join(lines, "\n")

	got := buildDirtyWorktreeFooter(stat)

	assert.Contains(t, got, "(... 10 lines omitted)")
}

func TestDirtyWorktreeFooter_EmptyPath(t *testing.T) {
	got := dirtyWorktreeFooter(context.Background(), "")
	assert.Empty(t, got, "missing worktreePath is a no-op — never trip the footer")
}

func TestDirtyWorktreeFooter_NonGitDirectory(t *testing.T) {
	dir := t.TempDir()
	got := dirtyWorktreeFooter(context.Background(), dir)
	assert.Empty(t, got, "git status failure must degrade silently to no footer")
}

func TestDirtyWorktreeFooter_CleanRepo(t *testing.T) {
	dir := initGitRepo(t)
	got := dirtyWorktreeFooter(context.Background(), dir)
	assert.Empty(t, got, "clean working tree must yield empty footer")
}

func TestDirtyWorktreeFooter_DirtyTrackedFile(t *testing.T) {
	dir := initGitRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed\n"), 0o644))

	got := dirtyWorktreeFooter(context.Background(), dir)

	require.NotEmpty(t, got, "modified tracked file must trigger the footer")
	assert.Contains(t, got, "README.md", "tracked diff stat should mention the file")
	assert.NotContains(t, got, "untracked file のみ")
}

func TestDirtyWorktreeFooter_UntrackedOnly(t *testing.T) {
	dir := initGitRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new.txt"), []byte("hello\n"), 0o644))

	got := dirtyWorktreeFooter(context.Background(), dir)

	require.NotEmpty(t, got, "untracked file must still be surfaced as dirty")
	assert.Contains(t, got, "untracked file のみ", "no tracked diff → placeholder branch")
}

// initGitRepo seeds a temp dir with a one-commit repo. Returns the abs path.
// Tests for `dirtyWorktreeFooter` need a real `git` index to exercise the
// `git status --porcelain` + `git diff HEAD --stat` shell-outs without
// mocking — same approach the rest of the package uses.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "T")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("seed\n"), 0o644))
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "seed")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "git %s failed: %s", strings.Join(args, " "), string(out))
}
