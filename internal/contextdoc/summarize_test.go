package contextdoc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSummarizeWithClaude_SetsWorktreeDir verifies that SummarizeWithClaude
// sets cmd.Dir to worktreePath so claude --resume can locate the session JSONL
// in ~/.claude/projects/<worktree-encoded>/<sessionID>.jsonl.
//
// This is a regression test for the bug where cmd.Dir was not set, causing
// claude to look in the daemon's CWD instead of the worktree path.
func TestSummarizeWithClaude_SetsWorktreeDir(t *testing.T) {
	// Create a temp directory as the fake worktree.
	worktree := t.TempDir()

	// cwdCapture will receive the CWD that the fake claude binary runs in.
	cwdCapture := filepath.Join(t.TempDir(), "cwd.txt")

	// Build a fake "claude" script that writes its CWD to cwdCapture and
	// outputs a minimal valid JSON summary.
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "claude")
	script := fmt.Sprintf(
		"#!/bin/sh\npwd > %s\necho '{\"status\":\"done\",\"goal\":\"done\",\"adopted_design\":\"done\"}'\n",
		cwdCapture,
	)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	// Prepend scriptDir to PATH so our fake "claude" is found first.
	t.Setenv("PATH", scriptDir+":"+os.Getenv("PATH"))

	summary, err := SummarizeWithClaude(context.Background(), "test-session-id", worktree)
	if err != nil {
		t.Fatalf("SummarizeWithClaude returned error: %v", err)
	}
	if summary.Status != "done" {
		t.Errorf("summary.Status = %q, want %q", summary.Status, "done")
	}

	// Verify the fake claude ran with worktree as its working directory.
	rawCWD, err := os.ReadFile(cwdCapture)
	if err != nil {
		t.Fatalf("read cwd capture file: %v", err)
	}
	gotCWD := strings.TrimSpace(string(rawCWD))
	if gotCWD != worktree {
		t.Errorf("claude ran with CWD=%q, want %q (cmd.Dir not set correctly)", gotCWD, worktree)
	}
}

// TestSummarizeWithClaude_EmptyWorktreePath verifies that an empty worktreePath
// is handled gracefully (falls through to command execution without setting Dir).
func TestSummarizeWithClaude_EmptyWorktreePath(t *testing.T) {
	cwdCapture := filepath.Join(t.TempDir(), "cwd.txt")

	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "claude")
	script := fmt.Sprintf(
		"#!/bin/sh\npwd > %s\necho '{\"status\":\"ok\",\"goal\":\"ok\",\"adopted_design\":\"ok\"}'\n",
		cwdCapture,
	)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	t.Setenv("PATH", scriptDir+":"+os.Getenv("PATH"))

	// Empty worktreePath: should not error; Dir defaults to process CWD.
	_, err := SummarizeWithClaude(context.Background(), "test-session-id", "")
	if err != nil {
		t.Fatalf("SummarizeWithClaude with empty worktreePath returned error: %v", err)
	}
}

// TestSummarizeWithClaude_CommandError verifies that a non-zero exit from
// claude is surfaced as an error with the session ID in the message.
func TestSummarizeWithClaude_CommandError(t *testing.T) {
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "claude")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	t.Setenv("PATH", scriptDir+":"+os.Getenv("PATH"))

	_, err := SummarizeWithClaude(context.Background(), "bad-session", "/tmp")
	if err == nil {
		t.Fatal("expected error when claude exits with status 1, got nil")
	}
	if !strings.Contains(err.Error(), "bad-session") {
		t.Errorf("error %q should mention session ID", err.Error())
	}
}
