package runner

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// TestRunBot_RejectsIncompleteOptions guards the validation seam so a
// missing field in the bot wiring fails fast with a clear message rather
// than crashing inside bwrap mid-run. We only test the validator (no real
// bwrap invocation) because the full integration path requires the
// sandbox binary.
func TestRunBot_RejectsIncompleteOptions(t *testing.T) {
	base := BotRunOptions{
		Cfg:               &config.Config{},
		Home:              "/home/test",
		WorktreePath:      "/tmp/wt",
		ClaudeProjectsDir: "/tmp/claude",
		SessionID:         "uuid",
		Prompt:            "hi",
		LogPath:           "/tmp/log",
		Timeout:           time.Minute,
	}
	cases := map[string]func(*BotRunOptions){
		"missing cfg":               func(o *BotRunOptions) { o.Cfg = nil },
		"missing home":              func(o *BotRunOptions) { o.Home = "" },
		"missing worktree":          func(o *BotRunOptions) { o.WorktreePath = "" },
		"missing claude projects":   func(o *BotRunOptions) { o.ClaudeProjectsDir = "" },
		"missing session id":        func(o *BotRunOptions) { o.SessionID = "" },
		"missing prompt":            func(o *BotRunOptions) { o.Prompt = "" },
		"missing log path":          func(o *BotRunOptions) { o.LogPath = "" },
		"non-positive timeout zero": func(o *BotRunOptions) { o.Timeout = 0 },
		"non-positive timeout neg":  func(o *BotRunOptions) { o.Timeout = -1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			opts := base
			mutate(&opts)
			_, err := RunBot(context.Background(), opts)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "bot run:")
		})
	}
}

// TestParseBotJSONResponse_ExtractsReplyAndUsage covers the
// `claude -p --output-format json` envelope: the bot's cost-cap guard
// (#21) needs `usage.input_tokens` / `usage.output_tokens`, and the
// dispatcher needs the `result` text as the reply body.
func TestParseBotJSONResponse_ExtractsReplyAndUsage(t *testing.T) {
	raw := []byte(`{
        "type": "result",
        "subtype": "success",
        "result": "hello world",
        "is_error": false,
        "usage": {"input_tokens": 1234, "output_tokens": 56}
    }`)
	reply, in, out := parseBotJSONResponse(raw)
	assert.Equal(t, "hello world", reply)
	assert.Equal(t, int64(1234), in)
	assert.Equal(t, int64(56), out)
}

// TestParseBotJSONResponse_FallsBackOnNonJSON guards against a CLI
// quirk: if claude emits something other than JSON we still surface the
// raw text as the reply rather than blackholing the run.
func TestParseBotJSONResponse_FallsBackOnNonJSON(t *testing.T) {
	reply, in, out := parseBotJSONResponse([]byte("plain text reply"))
	assert.Equal(t, "plain text reply", reply)
	assert.Zero(t, in)
	assert.Zero(t, out)
}

// TestParseBotJSONResponse_HandlesEmptyInput returns zero values without
// panicking — the runner relies on this for stdout-empty failure paths.
func TestParseBotJSONResponse_HandlesEmptyInput(t *testing.T) {
	reply, in, out := parseBotJSONResponse(nil)
	assert.Empty(t, reply)
	assert.Zero(t, in)
	assert.Zero(t, out)
}

// TestRunBot_RequiresInstallationToken locks in the #76 invariant: every
// bot run needs the GitHub App installation token in the sandbox's
// GH_TOKEN. Missing token is a hard error regardless of Streaming — the
// pre-#76 read-only Q&A PAT fallback was removed (read-only defense
// moved to the author allowlist #75).
func TestRunBot_RequiresInstallationToken(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		streaming := streaming
		t.Run(fmt.Sprintf("streaming=%t", streaming), func(t *testing.T) {
			opts := BotRunOptions{
				Cfg:               &config.Config{},
				Home:              "/home/test",
				WorktreePath:      "/tmp/wt",
				ClaudeProjectsDir: "/tmp/claude",
				SessionID:         "uuid",
				Prompt:            "hi",
				LogPath:           "/tmp/log",
				Timeout:           time.Minute,
				Streaming:         streaming,
				// InstallationToken intentionally empty
			}
			_, err := RunBot(context.Background(), opts)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "requires an installation token")
		})
	}
}

func TestBuildBwrapArgs_GitIdentityEnv(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath:   "/home/user/repos/proj--issue1",
		Home:           "/home/user",
		ContextFile:    "/tmp/symphony-context-test.md",
		GitAuthorName:  "symphony-bot-acme[bot]",
		GitAuthorEmail: "symphony-bot-acme[bot]@users.noreply.github.com",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	for _, want := range []string{
		"--setenv GIT_AUTHOR_NAME symphony-bot-acme[bot]",
		"--setenv GIT_COMMITTER_NAME symphony-bot-acme[bot]",
		"--setenv GIT_AUTHOR_EMAIL symphony-bot-acme[bot]@users.noreply.github.com",
		"--setenv GIT_COMMITTER_EMAIL symphony-bot-acme[bot]@users.noreply.github.com",
	} {
		if !strings.Contains(argStr, want) {
			t.Errorf("missing %q in args:\n%s", want, argStr)
		}
	}
}

func TestBuildBwrapArgs_GitIdentityEnvOmittedWhenEmpty(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	for _, banned := range []string{
		"GIT_AUTHOR_NAME",
		"GIT_AUTHOR_EMAIL",
		"GIT_COMMITTER_NAME",
		"GIT_COMMITTER_EMAIL",
	} {
		if strings.Contains(argStr, banned) {
			t.Errorf("env %q must not appear when GitAuthor* are empty:\n%s", banned, argStr)
		}
	}
}

func TestWriteBotContextFile_RoundTrip(t *testing.T) {
	path, cleanup, err := writeBotContextFile("hello world")
	require.NoError(t, err)
	defer cleanup()
	require.FileExists(t, path)
	cleanup()
	// Calling cleanup twice must be safe (the dispatcher always defers it).
	cleanup()
}

// TestAppendDisallowedToolsArg_EmptyToolsIsNoop verifies that an empty tools
// slice leaves args unchanged — preserving full-tool behaviour for every
// non-restricted mention.
func TestAppendDisallowedToolsArg_EmptyToolsIsNoop(t *testing.T) {
	args := []string{"claude", "-p"}
	got := appendDisallowedToolsArg(args, nil)
	assert.Equal(t, args, got, "nil tools must be a no-op")
	got = appendDisallowedToolsArg(args, []string{})
	assert.Equal(t, args, got, "empty tools must be a no-op")
}

// TestAppendDisallowedToolsArg_CommandBoardBlocksEditAndPRWrites verifies #346:
// commandBoardDisallowedTools blocks file edits, shell-escape, and PR-write
// Bash patterns. The list is joined with commas as the claude CLI expects.
func TestAppendDisallowedToolsArg_CommandBoardBlocksEditAndPRWrites(t *testing.T) {
	args := []string{"claude", "-p"}
	got := appendDisallowedToolsArg(args, commandBoardDisallowedTools)

	require.Len(t, got, len(args)+2, "must add exactly --disallowed-tools <value>")
	assert.Equal(t, "--disallowed-tools", got[len(args)])

	value := got[len(args)+1]
	// File edit tools must be blocked.
	for _, tool := range []string{"Edit", "Write", "NotebookEdit"} {
		assert.Contains(t, value, tool, "%s must be denied", tool)
	}
	// Shell-escape patterns must be blocked (#503 G4).
	for _, pattern := range []string{"Bash(bash:*)", "Bash(sh:*)", "Bash(zsh:*)", "Bash(env:*)"} {
		assert.Contains(t, value, pattern, "%s shell-escape must be denied", pattern)
	}
	// PR-write Bash patterns must be blocked.
	for _, pattern := range []string{
		"Bash(git commit:*)",
		"Bash(git push:*)",
		"Bash(gh pr create:*)",
		"Bash(gh pr edit:*)",
		"Bash(gh pr merge:*)",
		"Bash(gh pr close:*)",
	} {
		assert.Contains(t, value, pattern, "%s must be denied", pattern)
	}
	// Read-only patterns must NOT appear in the denial list.
	assert.NotContains(t, value, "Bash(gh issue", "gh issue subcommands must stay allowed")
	assert.NotContains(t, value, "Read", "read-only file access must stay allowed")
}

// TestDisallowedToolsFor_ParentIssueTakesPrecedence verifies #503: when both
// DisableEditingParentIssue and DisableEditing are true, parent-issue tools win.
func TestDisallowedToolsFor_ParentIssueTakesPrecedence(t *testing.T) {
	opts := BotRunOptions{DisableEditing: true, DisableEditingParentIssue: true}
	got := disallowedToolsFor(opts)
	assert.Equal(t, parentIssueDisallowedTools, got,
		"parent-issue tools must take precedence over command-board tools")
}

// TestDisallowedToolsFor_CommandBoardOnly verifies command-board tools are
// returned when only DisableEditing is true.
func TestDisallowedToolsFor_CommandBoardOnly(t *testing.T) {
	opts := BotRunOptions{DisableEditing: true}
	got := disallowedToolsFor(opts)
	assert.Equal(t, commandBoardDisallowedTools, got)
}

// TestDisallowedToolsFor_NeitherFlagReturnsNil verifies that without either
// flag, disallowedToolsFor returns nil (no-op for appendDisallowedToolsArg).
func TestDisallowedToolsFor_NeitherFlagReturnsNil(t *testing.T) {
	opts := BotRunOptions{}
	assert.Nil(t, disallowedToolsFor(opts))
}

// TestBuildAppendSystemPrompt_AlwaysIncludesNoPlanModeGuard guards #435 案2:
// the ExitPlanMode inhibitor must be present in the --append-system-prompt
// value regardless of whether a base prompt is supplied. This prevents Claude
// from entering the plan-first workflow on every bot and pool turn.
func TestBuildAppendSystemPrompt_AlwaysIncludesNoPlanModeGuard(t *testing.T) {
	for _, base := range []string{"", "Tasks comment: https://example.com/1#issuecomment-99"} {
		t.Run(fmt.Sprintf("base=%q", base), func(t *testing.T) {
			got := BuildAppendSystemPrompt(base)
			assert.Contains(t, got, "ExitPlanMode",
				"ExitPlanMode inhibitor must be present regardless of base prompt")
		})
	}
}

// TestBuildAppendSystemPrompt_CombinesWithBase guards that when a base prompt
// (e.g. Tasks comment URL) is supplied it still appears in the final value,
// separated from the inhibitor by a blank line.
func TestBuildAppendSystemPrompt_CombinesWithBase(t *testing.T) {
	base := "Tasks comment: https://github.com/o/r/issues/1#issuecomment-42"
	got := BuildAppendSystemPrompt(base)
	assert.Contains(t, got, base, "base prompt must be preserved in output")
	assert.Contains(t, got, "ExitPlanMode", "inhibitor must still be present")
	// Inhibitor must come first so it takes precedence over any later instructions.
	inhibitorIdx := strings.Index(got, "ExitPlanMode")
	baseIdx := strings.Index(got, base)
	assert.Less(t, inhibitorIdx, baseIdx, "inhibitor must precede the base prompt")
}

// TestBuildAppendSystemPrompt_EmptyBaseReturnsInhibitorOnly verifies that
// passing an empty base returns just the inhibitor constant, not an
// inhibitor + trailing blank lines.
func TestBuildAppendSystemPrompt_EmptyBaseReturnsInhibitorOnly(t *testing.T) {
	got := BuildAppendSystemPrompt("")
	assert.NotContains(t, got, "\n\n",
		"no blank-line separator when base is empty")
}
