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
	assert.False(t, sres.claudeAuth401)
	require.NotEmpty(t, sres.rawResponse)

	reply, in, out := parseBotJSONResponse(sres.rawResponse)
	assert.Equal(t, "done", reply)
	assert.Equal(t, int64(10), in)
	assert.Equal(t, int64(5), out)
}

// TestRunClaudeStreamingLoop_LastResultEventWinsForResume locks in the
// contract that RunBotResume relies on (#234): when claude `--resume`
// auto-injects a "Continue from where you left off." turn and then processes
// our re-submitted mention, two `type=result` events arrive in order. The
// streaming loop must surface the LAST one in rawResponse so the auto-inject
// sentinel ("No response requested." per PoC #233) does not leak to callers.
func TestRunClaudeStreamingLoop_LastResultEventWinsForResume(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            5 * time.Second,
		ToolIdleTimeout:        15 * time.Second,
		HeartbeatCheckInterval: 50 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	autoInject := `{"type":"result","is_error":false,"result":"No response requested.","usage":{"input_tokens":5,"output_tokens":3}}`
	mention := `{"type":"result","is_error":false,"result":"the actual mention answer","usage":{"input_tokens":42,"output_tokens":21}}`
	script := `printf '%s\n%s\n' '` + autoInject + `' '` + mention + `'`
	cmd, pipe := streamingTestCmd(t, script)

	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	require.NoError(t, cmd.Wait())

	require.NotEmpty(t, sres.rawResponse)
	reply, in, out := parseBotJSONResponse(sres.rawResponse)
	assert.Equal(t, "the actual mention answer", reply,
		"the LAST result event must win so the auto-inject sentinel is not surfaced to callers")
	assert.Equal(t, int64(42), in, "usage tokens must come from the mention turn, not the auto-inject")
	assert.Equal(t, int64(21), out)
}

// TestRunClaudeStreamingLoop_401_SetsClaudeAuth401Flag verifies that a
// type=result event with is_error=true and api_error_status=401 sets the
// claudeAuth401 flag and captures the session_id for --resume retry (#158).
func TestRunClaudeStreamingLoop_401_SetsClaudeAuth401Flag(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            5 * time.Second,
		ToolIdleTimeout:        15 * time.Second,
		HeartbeatCheckInterval: 50 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
	}

	payload := `{"type":"result","is_error":true,"api_error_status":401,"result":"Failed to authenticate. API Error: 401 Invalid authentication credentials","session_id":"sess-abc123","usage":{"input_tokens":201304,"output_tokens":10}}`
	script := `printf '%s\n' '` + payload + `'`
	cmd, pipe := streamingTestCmd(t, script)

	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	_ = cmd.Wait()

	assert.True(t, sres.claudeAuth401, "claudeAuth401 must be set when api_error_status=401")
	assert.True(t, sres.isError, "isError must be set when is_error=true")
	assert.Equal(t, "sess-abc123", sres.sessionID, "sessionID must be captured from result event")
	require.NotEmpty(t, sres.rawResponse)
}

// TestFinalizeClaudeRun_401_ReturnsClaudeAuth401Cause verifies that
// finalizeClaudeRun maps sres.claudeAuth401=true to killCauseClaudeAuth401
// and preserves the session_id in the returned claudeOutput (#158).
func TestFinalizeClaudeRun_401_ReturnsClaudeAuth401Cause(t *testing.T) {
	cfg := testRunnerCfg()
	sres := streamingLoopResult{
		claudeAuth401: true,
		sessionID:     "sess-xyz",
		isError:       true,
	}
	// runErr can be nil (claude exited 0 but still reported an auth error)
	// or non-nil; either way the 401 cause must take precedence.
	out, err := finalizeClaudeRun(nil, sres, cfg, "")
	require.Error(t, err)
	assert.Equal(t, killCauseClaudeAuth401, out.cause)
	assert.Equal(t, "sess-xyz", out.sessionID)
	assert.Contains(t, err.Error(), "claude_auth_401")
}

// TestFinalizeClaudeRun_401_TakesPrecedenceOverRuntimeError verifies that
// a 401 result is not misclassified as runtime_error even when runErr != nil.
func TestFinalizeClaudeRun_401_TakesPrecedenceOverRuntimeError(t *testing.T) {
	cfg := testRunnerCfg()
	// Simulate: claude exited non-zero (runErr != nil) AND 401 in result event.
	runErr := exec.Command("sh", "-c", "exit 1").Run()
	require.Error(t, runErr)

	sres := streamingLoopResult{claudeAuth401: true, isError: true, sessionID: "s1"}
	out, err := finalizeClaudeRun(runErr, sres, cfg, "")
	require.Error(t, err)
	assert.Equal(t, killCauseClaudeAuth401, out.cause,
		"401 must take precedence over runtime_error even when process exited non-zero")
}

// TestIs401Response verifies the JSON detector for the simple (non-streaming)
// bot path and edge cases.
func TestIs401Response(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want bool
	}{
		{
			"401 error",
			[]byte(`{"is_error":true,"api_error_status":401,"result":"Failed to authenticate. API Error: 401 Invalid authentication credentials"}`),
			true,
		},
		{
			"non-401 error (403)",
			[]byte(`{"is_error":true,"api_error_status":403,"result":"Forbidden"}`),
			false,
		},
		{
			"success (no error)",
			[]byte(`{"is_error":false,"result":"hello","usage":{"input_tokens":10,"output_tokens":5}}`),
			false,
		},
		{"empty", nil, false},
		{"non-json", []byte("plain text"), false},
		{
			"401 but is_error false (should not match)",
			[]byte(`{"is_error":false,"api_error_status":401}`),
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := is401Response(tt.raw)
			assert.Equal(t, tt.want, got)
		})
	}
}
