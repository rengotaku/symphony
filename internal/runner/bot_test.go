package runner

import (
	"context"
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

// TestRunBot_RejectsMissingSandboxBotPAT guards the defense-in-depth check
// added in #26 review: even with all BotRunOptions fields set, RunBot must
// refuse to run claude when the bot-scoped read-only PAT is missing. The
// alternative (silently falling back to SandboxPAT) would re-introduce the
// push/PR-write rights the split was designed to remove.
func TestRunBot_RejectsMissingSandboxBotPAT(t *testing.T) {
	opts := BotRunOptions{
		Cfg:               &config.Config{SandboxPAT: "ghp_coding"}, // SandboxBotPAT intentionally empty
		Home:              "/home/test",
		WorktreePath:      "/tmp/wt",
		ClaudeProjectsDir: "/tmp/claude",
		SessionID:         "uuid",
		Prompt:            "hi",
		LogPath:           "/tmp/log",
		Timeout:           time.Minute,
	}
	_, err := RunBot(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SandboxBotPAT")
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

// TestRunBot_QAModeRejectsInstallationToken locks in the #59 defense-in-depth
// gate: even with all required fields set, RunBot must refuse to start when
// the Q&A path is asked to carry a write credential.
func TestRunBot_QAModeRejectsInstallationToken(t *testing.T) {
	opts := BotRunOptions{
		Cfg:               &config.Config{SandboxBotPAT: "ghp_ro"},
		Home:              "/home/test",
		WorktreePath:      "/tmp/wt",
		ClaudeProjectsDir: "/tmp/claude",
		SessionID:         "uuid",
		Prompt:            "hi",
		LogPath:           "/tmp/log",
		Timeout:           time.Minute,
		InstallationToken: "ghs_must_not_appear",
		Mode:              "", // Q&A
	}
	_, err := RunBot(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not carry an installation token")
}

// TestRunBot_PROpsRequiresInstallationToken locks in the same gate from the
// other direction: PR Ops dispatch with a missing install token must abort
// before bwrap runs.
func TestRunBot_PROpsRequiresInstallationToken(t *testing.T) {
	opts := BotRunOptions{
		Cfg:               &config.Config{SandboxBotPAT: "ghp_ro"},
		Home:              "/home/test",
		WorktreePath:      "/tmp/wt",
		ClaudeProjectsDir: "/tmp/claude",
		SessionID:         "uuid",
		Prompt:            "hi",
		LogPath:           "/tmp/log",
		Timeout:           time.Minute,
		Mode:              "pr_ops",
	}
	_, err := RunBot(context.Background(), opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires an installation token")
}

func TestBuildBwrapArgs_GitIdentityEnv(t *testing.T) {
	cfg := sandboxConfig{
		WorktreePath:   "/home/user/repos/proj--issue1",
		Home:           "/home/user",
		ContextFile:    "/tmp/symphony-context-test.md",
		GitAuthorName:  "symphony-bot-acme[bot]",
		GitAuthorEmail: "symphony-bot-acme[bot]@users.noreply.github.com",
	}
	args := buildBwrapArgs(cfg)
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
	cfg := sandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgs(cfg)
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
