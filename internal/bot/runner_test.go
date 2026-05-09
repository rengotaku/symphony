package bot

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// TestBotRunner_Run_PassesSessionFlagsThrough asserts the bot wrapper hands
// the session_id + resume flag through to runner.RunBot, plus pre-creates
// the per-cwd Claude projects directory required by the sandbox bind.
func TestBotRunner_Run_PassesSessionFlagsThrough(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	captured := make(chan runner.BotRunOptions, 1)
	br := NewBotRunner(&config.Config{}, tmp).
		WithTimeout(2 * time.Minute).
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			captured <- opts
			return runner.BotRunResult{Reply: "ok"}, nil
		})

	in := BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 9},
		WorktreePath: wt,
		SessionID:    "session-uuid",
		IsResume:     true,
		Prompt:       "hello",
	}
	out, err := br.Run(context.Background(), in)
	require.NoError(t, err)
	assert.Equal(t, "ok", out.Reply)

	opts := <-captured
	assert.Equal(t, "session-uuid", opts.SessionID)
	assert.True(t, opts.Resume, "IsResume must propagate to runner.BotRunOptions.Resume")
	assert.Equal(t, wt, opts.WorktreePath)
	assert.NotEmpty(t, opts.ClaudeProjectsDir, "claude projects dir must be ensured")
	assert.Equal(t, 2*time.Minute, opts.Timeout)
	assert.True(t, strings.HasPrefix(opts.LogPath, tmp), "log path must live under home")
}

func TestBotRunner_Run_FirstTurnUsesNewSession(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	var resumeFlag bool
	br := NewBotRunner(&config.Config{}, tmp).
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			resumeFlag = opts.Resume
			return runner.BotRunResult{Reply: "ok"}, nil
		})
	_, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 9},
		WorktreePath: wt,
		SessionID:    "session-uuid",
		IsResume:     false,
		Prompt:       "hello",
	})
	require.NoError(t, err)
	assert.False(t, resumeFlag, "first turn must use --session-id (Resume=false)")
}

func TestBotLogName_DistinctPerInvocation(t *testing.T) {
	in := BotRunInput{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 1}}
	a := botLogName(in)
	time.Sleep(time.Second + 50*time.Millisecond)
	b := botLogName(in)
	assert.NotEqual(t, a, b, "log names must include a timestamp so consecutive runs do not overwrite")
	assert.Contains(t, a, "owner_repo_1", "thread key must be present in log name")
}

func TestSafeFilename_ReplacesShellMetacharacters(t *testing.T) {
	got := safeFilename("owner/repo#42")
	assert.Equal(t, "owner_repo_42", got)
}

func mkdirAll(path string) error {
	return os.MkdirAll(path, 0o700)
}
