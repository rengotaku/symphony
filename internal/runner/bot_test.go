package runner

import (
	"context"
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

func TestWriteBotContextFile_RoundTrip(t *testing.T) {
	path, cleanup, err := writeBotContextFile("hello world")
	require.NoError(t, err)
	defer cleanup()
	require.FileExists(t, path)
	cleanup()
	// Calling cleanup twice must be safe (the dispatcher always defers it).
	cleanup()
}
