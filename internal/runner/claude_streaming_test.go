package runner

import (
	"io"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// shortenKillGrace replaces the SIGTERM→SIGKILL grace with 10ms for the
// lifetime of the test so a watchdog kill in unit tests does not pay the
// 3-second production grace.
func shortenKillGrace(t *testing.T) {
	t.Helper()
	orig := killProcessGroupGrace
	killProcessGroupGrace = 10 * time.Millisecond
	t.Cleanup(func() { killProcessGroupGrace = orig })
}

// streamingTestCmd builds a shell-backed cmd that prints `script` lines to
// stdout. SysProcAttr is set so killProcessGroup can address the group.
func streamingTestCmd(t *testing.T, script string) (*exec.Cmd, io.ReadCloser) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdoutPipe, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	return cmd, stdoutPipe
}

// TestRunClaudeStreamingLoop_IdleTimeoutKillsWhenIdle: with no tool_use in
// flight, going silent past IdleTimeout must trigger a heartbeat kill. The
// shell sleeps 5s; the watchdog should fire well before that.
func TestRunClaudeStreamingLoop_IdleTimeoutKillsWhenIdle(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            200 * time.Millisecond,
		ToolIdleTimeout:        5 * time.Second,
		HeartbeatCheckInterval: 50 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	// Empty-content assistant event keeps inFlightTools == 0, so the
	// watchdog uses IdleTimeout.
	script := `printf '{"type":"assistant","message":{"content":[]}}\n'; sleep 5`
	cmd, pipe := streamingTestCmd(t, script)

	start := time.Now()
	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	_ = cmd.Wait()
	elapsed := time.Since(start)

	assert.True(t, sres.heartbeatKilled, "expected idle_timeout to trigger heartbeat kill")
	assert.False(t, sres.rateLimitExceeded)
	assert.Less(t, elapsed, 3*time.Second, "kill must happen well before the child's natural sleep")
}

// TestRunClaudeStreamingLoop_ToolIdleSuppressesIdleKill: while a tool_use
// is open, IdleTimeout no longer governs — ToolIdleTimeout does. With a
// short IdleTimeout (50ms) but a long ToolIdleTimeout (5s), the run must
// not be killed in the 1s window before the child exits naturally.
func TestRunClaudeStreamingLoop_ToolIdleSuppressesIdleKill(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            50 * time.Millisecond,
		ToolIdleTimeout:        5 * time.Second,
		HeartbeatCheckInterval: 30 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	script := `printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash"}]}}\n'; sleep 1`
	cmd, pipe := streamingTestCmd(t, script)

	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	_ = cmd.Wait()

	assert.False(t, sres.heartbeatKilled, "open tool_use must defer kill to ToolIdleTimeout")
}

// TestRunClaudeStreamingLoop_ToolIdleTimeoutKillsWhenStuck: when a tool_use
// stays open past ToolIdleTimeout, the watchdog still kills. This guards
// against the inverse regression (open tool_use becoming an indefinite
// "watchdog disabled" state).
func TestRunClaudeStreamingLoop_ToolIdleTimeoutKillsWhenStuck(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            30 * time.Millisecond,
		ToolIdleTimeout:        300 * time.Millisecond,
		HeartbeatCheckInterval: 30 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	script := `printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash"}]}}\n'; sleep 5`
	cmd, pipe := streamingTestCmd(t, script)

	start := time.Now()
	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	_ = cmd.Wait()
	elapsed := time.Since(start)

	assert.True(t, sres.heartbeatKilled, "ToolIdleTimeout must still kill a stuck tool_use")
	assert.GreaterOrEqual(t, elapsed, 250*time.Millisecond,
		"kill must not fire before ToolIdleTimeout (300ms with margin)")
	assert.Less(t, elapsed, 3*time.Second, "kill must happen well before the child's natural sleep")
}

// TestRunClaudeStreamingLoop_CompletesNormallyWhenResultReceived: a clean
// finish (single result event then EOF) must leave heartbeatKilled=false
// and surface the result event's JSON in rawResponse for parseBotJSONResponse.
func TestRunClaudeStreamingLoop_CompletesNormallyWhenResultReceived(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            5 * time.Second,
		ToolIdleTimeout:        15 * time.Second,
		HeartbeatCheckInterval: 50 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	payload := `{"type":"result","is_error":false,"result":"done","usage":{"input_tokens":10,"output_tokens":5}}`
	script := `printf '%s\n' '` + payload + `'`
	cmd, pipe := streamingTestCmd(t, script)

	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	require.NoError(t, cmd.Wait())

	assert.False(t, sres.heartbeatKilled)
	assert.False(t, sres.isError)
	require.NotEmpty(t, sres.rawResponse)

	reply, in, out := parseBotJSONResponse(sres.rawResponse)
	assert.Equal(t, "done", reply)
	assert.Equal(t, int64(10), in)
	assert.Equal(t, int64(5), out)
}
