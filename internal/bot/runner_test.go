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

// TestBotRunner_Run_PROpsUsesClaudeTimeout asserts that Mode == ModePROps
// causes the dispatcher to pass cfg.Runner.ClaudeTimeout (the streaming
// watchdog's hard cap) instead of the Q&A 5-minute DefaultBotTimeout. The
// streaming path inside runner.RunBot ignores opts.Timeout for actual
// kill decisions, but the cap is still surfaced here so a misrouted call
// (or a future downgrade to the simple path) cannot silently inherit a
// 5-minute wall-clock.
func TestBotRunner_Run_PROpsUsesClaudeTimeout(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	cfg := &config.Config{}
	cfg.Runner.ClaudeTimeout = 30 * time.Minute

	captured := make(chan runner.BotRunOptions, 1)
	br := NewBotRunner(cfg, tmp).
		WithTimeout(5 * time.Minute). // Q&A budget — must NOT be used for pr_ops
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			captured <- opts
			return runner.BotRunResult{Reply: "ok"}, nil
		})

	_, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 58},
		WorktreePath: wt,
		SessionID:    "uuid",
		Prompt:       "make ci",
		Mode:         ModePROps,
	})
	require.NoError(t, err)

	opts := <-captured
	assert.Equal(t, 30*time.Minute, opts.Timeout, "pr_ops must use cfg.Runner.ClaudeTimeout")
	assert.Equal(t, string(ModePROps), opts.Mode, "Mode must propagate through")
}

// TestBotRunner_Run_IssueOpsKeepsDefaultTimeout asserts the non-pr_ops
// modes still use WithTimeout / DefaultBotTimeout. Guards against an
// over-eager change that switches all modes to ClaudeTimeout.
func TestBotRunner_Run_IssueOpsKeepsDefaultTimeout(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	cfg := &config.Config{}
	cfg.Runner.ClaudeTimeout = 30 * time.Minute

	captured := make(chan runner.BotRunOptions, 1)
	br := NewBotRunner(cfg, tmp).
		WithTimeout(5 * time.Minute).
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			captured <- opts
			return runner.BotRunResult{Reply: "ok"}, nil
		})

	_, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 58},
		WorktreePath: wt,
		SessionID:    "uuid",
		Prompt:       "rewrite the issue body",
		Mode:         ModeIssueOps,
	})
	require.NoError(t, err)

	opts := <-captured
	assert.Equal(t, 5*time.Minute, opts.Timeout, "issue_ops must keep the Q&A timeout")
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

// TestBotRunner_Run_CreatesSalvageStateFiles asserts the #50 salvage
// state-file plumbing: a per-run dir is created and both ActionLogPath
// and NoActionFlagPath are passed to runner.RunBot as pre-existing
// empty files. The runner.RunBot call site needs both to be ready
// before bwrap starts (bwrap rejects --bind on missing paths).
func TestBotRunner_Run_CreatesSalvageStateFiles(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	var captured runner.BotRunOptions
	br := NewBotRunner(&config.Config{}, tmp).
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			captured = opts
			return runner.BotRunResult{Reply: "ok"}, nil
		})
	_, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 9},
		WorktreePath: wt,
		SessionID:    "uuid",
		Prompt:       "hello",
	})
	require.NoError(t, err)

	require.NotEmpty(t, captured.ActionLogPath, "action log path must be set")
	require.NotEmpty(t, captured.NoActionFlagPath, "no_action flag path must be set")

	// Both paths must point at pre-existing empty files at the time
	// runner.RunBot was called. We cannot observe the inside-runFn state
	// after the defer cleanup, but we can verify the captured paths
	// lived under the per-run state dir layout.
	assert.Contains(t, captured.ActionLogPath, "run-state",
		"action log must live under <home>/.config/symphony/run-state/")
	assert.Contains(t, captured.NoActionFlagPath, "run-state",
		"no_action flag must live under <home>/.config/symphony/run-state/")
}

// TestBotRunner_Run_PropagatesNoActionFlag asserts BotRunOutput.NoAction
// mirrors runner.BotRunResult.NoAction so the dispatcher's salvage
// branch sees what the Stop hook recorded.
func TestBotRunner_Run_PropagatesNoActionFlag(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	br := NewBotRunner(&config.Config{}, tmp).
		WithRunFn(func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "", NoAction: true}, nil
		})
	out, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 11},
		WorktreePath: wt,
		SessionID:    "uuid",
		Prompt:       "hello",
	})
	require.NoError(t, err)
	assert.True(t, out.NoAction, "NoAction must propagate from runner.BotRunResult to BotRunOutput")
}

// TestBotRunner_Run_CleansUpStateDir verifies the per-run state dir is
// removed once Run returns, so /run-state/ does not accumulate empty
// dirs on a long-lived daemon.
func TestBotRunner_Run_CleansUpStateDir(t *testing.T) {
	tmp := t.TempDir()
	wt := tmp + "/worktree"
	require.NoError(t, mkdirAll(wt))

	var captured runner.BotRunOptions
	br := NewBotRunner(&config.Config{}, tmp).
		WithRunFn(func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			captured = opts
			// Sanity check: the state files exist at the runFn callsite.
			if _, statErr := os.Stat(opts.ActionLogPath); statErr != nil {
				t.Errorf("ActionLogPath must exist during runFn: %v", statErr)
			}
			if _, statErr := os.Stat(opts.NoActionFlagPath); statErr != nil {
				t.Errorf("NoActionFlagPath must exist during runFn: %v", statErr)
			}
			return runner.BotRunResult{Reply: "ok"}, nil
		})
	_, err := br.Run(context.Background(), BotRunInput{
		Thread:       ThreadKey{NameWithOwner: "owner/repo", Number: 12},
		WorktreePath: wt,
		SessionID:    "uuid",
		Prompt:       "hello",
	})
	require.NoError(t, err)

	if _, statErr := os.Stat(captured.ActionLogPath); !os.IsNotExist(statErr) {
		t.Errorf("ActionLogPath must be cleaned up after Run (stat err=%v)", statErr)
	}
}

func mkdirAll(path string) error {
	return os.MkdirAll(path, 0o700)
}
