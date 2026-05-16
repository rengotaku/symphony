package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestTranscriptFilePath_FollowsClaudeConvention(t *testing.T) {
	got := transcriptFilePath("/home/u", "/home/u/Workspace/repo/repo--feat-issue-1-abc", "sid-xyz")
	want := "/home/u/.claude/projects/-home-u-Workspace-repo-repo--feat-issue-1-abc/sid-xyz.jsonl"
	assert.Equal(t, want, got)
}

// Regression for issue #114: worktree base containing '.' (e.g. ~/.symphony/...)
// must encode '.' → '-' so /compact can locate the JSONL claude actually
// wrote. Before #114 only '/' was replaced and /compact's transcript
// lookup silently fell through (best-effort path).
func TestTranscriptFilePath_ReplacesDots(t *testing.T) {
	got := transcriptFilePath("/home/u", "/home/u/.symphony/repo/repo--feat-issue-1-abc", "sid-xyz")
	want := "/home/u/.claude/projects/-home-u--symphony-repo-repo--feat-issue-1-abc/sid-xyz.jsonl"
	assert.Equal(t, want, got)
}

func TestLastInputTokens_AbsentTranscriptReturnsNoUsage(t *testing.T) {
	tmp := t.TempDir()
	tokens, ok, err := lastInputTokens(tmp, "/some/cwd", "sid-missing")
	require.NoError(t, err)
	assert.False(t, ok, "missing transcript must report no usage")
	assert.Equal(t, int64(0), tokens)
}

func TestLastInputTokens_ParsesTopLevelUsage(t *testing.T) {
	tmp := t.TempDir()
	worktree := "/work/tree"
	sid := "abc"
	dir := filepath.Join(tmp, ".claude", "projects", strings.ReplaceAll(worktree, "/", "-"))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	transcript := filepath.Join(dir, sid+".jsonl")
	body := `{"type":"assistant","message":{"usage":{"input_tokens":100}}}` + "\n" +
		`{"type":"result","usage":{"input_tokens":42,"cache_read_input_tokens":8,"cache_creation_input_tokens":2}}` + "\n"
	require.NoError(t, os.WriteFile(transcript, []byte(body), 0o600))

	tokens, ok, err := lastInputTokens(tmp, worktree, sid)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, int64(52), tokens, "must sum input + cache_read + cache_creation from the LAST event")
}

func TestLastInputTokens_FallsBackToMessageUsage(t *testing.T) {
	tmp := t.TempDir()
	worktree := "/w"
	sid := "x"
	dir := filepath.Join(tmp, ".claude", "projects", strings.ReplaceAll(worktree, "/", "-"))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	transcript := filepath.Join(dir, sid+".jsonl")
	body := `{"type":"assistant","message":{"usage":{"input_tokens":777}}}` + "\n"
	require.NoError(t, os.WriteFile(transcript, []byte(body), 0o600))

	tokens, ok, err := lastInputTokens(tmp, worktree, sid)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, int64(777), tokens)
}

func TestLastInputTokens_IgnoresMalformedLines(t *testing.T) {
	tmp := t.TempDir()
	worktree := "/w"
	sid := "x"
	dir := filepath.Join(tmp, ".claude", "projects", strings.ReplaceAll(worktree, "/", "-"))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	transcript := filepath.Join(dir, sid+".jsonl")
	body := "not json\n" + `{"type":"result","usage":{"input_tokens":50}}` + "\nalso not json\n"
	require.NoError(t, os.WriteFile(transcript, []byte(body), 0o600))

	tokens, ok, err := lastInputTokens(tmp, worktree, sid)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, int64(50), tokens)
}

func TestCompactTimeoutFor_CapsAt5Minutes(t *testing.T) {
	got := compactTimeoutFor(config.RunnerConfig{ClaudeTimeout: 30 * time.Minute})
	assert.Equal(t, 5*time.Minute, got, "must clamp to 5-minute cap when ClaudeTimeout is larger")

	got = compactTimeoutFor(config.RunnerConfig{ClaudeTimeout: 60 * time.Second})
	assert.Equal(t, 60*time.Second, got, "must use ClaudeTimeout when it is below the cap")
}

func TestTotalInputTokens_SumsAllSlots(t *testing.T) {
	assert.Equal(t, int64(30), totalInputTokens(10, 15, 5))
	assert.Equal(t, int64(0), totalInputTokens(0, 0, 0))
}
