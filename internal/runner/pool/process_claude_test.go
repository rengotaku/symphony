package pool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// writeFakeClaude emits a /bin/sh script that simulates a long-running
// claude in stream-json mode: for every newline on stdin it writes one
// assistant + one result event. The trap toggle lets a test force the
// SIGKILL fallback by making the script ignore SIGTERM.
//
// The script intentionally uses only POSIX shell features so it runs
// without bwrap or any sandbox machinery — process_claude_test.go's
// goal is to exercise the exec.Cmd lifecycle (Wait + signal handling),
// not the stream-json semantics (covered by stream_session_test.go).
func writeFakeClaude(t *testing.T, ignoreTerm bool) string {
	t.Helper()
	trap := ""
	if ignoreTerm {
		trap = "trap '' TERM\n"
	}
	// After stdin EOF, ignoreTerm mode loops forever so the only way out
	// is SIGKILL. Without ignoreTerm we let the script exit naturally
	// (read returns EOF → while loop ends → script exits 0).
	postLoop := ""
	if ignoreTerm {
		postLoop = "while :; do sleep 0.05; done\n"
	}
	script := "#!/bin/sh\n" + trap + `
while IFS= read -r line; do
    printf '%s\n' '{"type":"assistant","session_id":"fake-session","message":{"content":[{"type":"text","text":"echo"}]}}'
    printf '%s\n' '{"type":"result","session_id":"fake-session"}'
done
` + postLoop
	path := filepath.Join(t.TempDir(), "fake-claude.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude script: %v", err)
	}
	return path
}

// newTestClaudeProcess spawns the fake-claude script as a long-running
// process and returns the wrapping claudeProcess. Mirrors the production
// setup in spawner_bwrap.go (Setpgid for group-wide signalling).
func newTestClaudeProcess(t *testing.T, ignoreTerm bool) *claudeProcess {
	t.Helper()
	script := writeFakeClaude(t, ignoreTerm)
	cmd := exec.Command("/bin/sh", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = os.Stderr // surface unexpected script errors in test logs

	p, err := newClaudeProcess(cmd, nil, "")
	if err != nil {
		t.Fatalf("newClaudeProcess: %v", err)
	}
	return p
}

func TestClaudeProcess_SendTurnAndClose(t *testing.T) {
	p := newTestClaudeProcess(t, false)

	if !p.Alive() {
		t.Fatalf("Alive=false right after spawn")
	}

	res := p.SendTurn(context.Background(), Turn{Prompt: "hello"})
	if res.Err != nil {
		t.Fatalf("SendTurn: %v", res.Err)
	}
	if res.AssistantText != "echo" {
		t.Errorf("AssistantText = %q, want %q", res.AssistantText, "echo")
	}
	if got := p.SessionID(); got != "fake-session" {
		t.Errorf("SessionID = %q, want fake-session", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	report := p.Close(ctx, 2*time.Second)
	if report.ForcedKill {
		t.Errorf("ForcedKill=true on graceful close — SIGTERM should have sufficed")
	}
	if p.Alive() {
		t.Errorf("Alive=true after Close")
	}
}

func TestClaudeProcess_MultipleTurns(t *testing.T) {
	p := newTestClaudeProcess(t, false)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = p.Close(ctx, 2*time.Second)
	}()

	for i := 0; i < 3; i++ {
		res := p.SendTurn(context.Background(), Turn{Prompt: "ping"})
		if res.Err != nil {
			t.Fatalf("turn %d: %v", i, res.Err)
		}
		if res.AssistantText != "echo" {
			t.Errorf("turn %d AssistantText = %q", i, res.AssistantText)
		}
	}
}

func TestClaudeProcess_CloseForcesKillWhenSigtermIgnored(t *testing.T) {
	p := newTestClaudeProcess(t, true /* ignore SIGTERM */)

	// Confirm the process is healthy first so the test is asserting the
	// grace-expiry path rather than a startup failure.
	res := p.SendTurn(context.Background(), Turn{Prompt: "hi"})
	if res.Err != nil {
		t.Fatalf("pre-close SendTurn: %v", res.Err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	report := p.Close(ctx, 200*time.Millisecond)
	elapsed := time.Since(start)

	if !report.ForcedKill {
		t.Errorf("ForcedKill=false, want true when SIGTERM is ignored")
	}
	if elapsed < 200*time.Millisecond {
		t.Errorf("Close returned before grace expired (%v) — escalation likely racy", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Errorf("Close took too long (%v) — SIGKILL fallback should be prompt", elapsed)
	}
	if p.Alive() {
		t.Errorf("Alive=true after forced kill")
	}
}

func TestClaudeProcess_AliveReflectsProcessExit(t *testing.T) {
	p := newTestClaudeProcess(t, false)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.Close(ctx, 500*time.Millisecond)
	}()

	if !p.Alive() {
		t.Fatalf("Alive=false right after spawn")
	}

	// Force the script to exit by closing stdin from our side. The session's
	// Close closes stdin, which makes the `read` builtin return EOF and the
	// while-loop terminates.
	if err := p.session.Close(); err != nil {
		t.Fatalf("session.Close: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !p.Alive() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("Alive=true 2s after stdin close — wait goroutine did not observe exit")
}

func TestClaudeProcess_CloseIsIdempotent(t *testing.T) {
	p := newTestClaudeProcess(t, false)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := p.Close(ctx, 2*time.Second)
	second := p.Close(ctx, 2*time.Second)

	if first.ExitCode != second.ExitCode {
		t.Errorf("ExitCode differs across Close calls: %d vs %d", first.ExitCode, second.ExitCode)
	}
}
