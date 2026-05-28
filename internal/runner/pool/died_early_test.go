package pool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
	"symphony/internal/sysevent"
)

// openTestStore opens an in-memory-backed metrics.Store for the test.
func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// listSysEventsPool returns all sys_events rows for the test.
func listSysEventsPool(t *testing.T, s *metrics.Store) []metrics.SysEvent {
	t.Helper()
	rows, err := s.ListSysEvents(context.Background(), metrics.SysEventsFilter{Limit: 1000})
	require.NoError(t, err)
	return rows
}

// --- redactStderr tests ---

func TestRedactStderr_HostHomePath(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"/home/takuya/foo/bar", "~/foo/bar"},
		{"/home/takuya/.symphony/sandbox/bin", "~/.symphony/sandbox/bin"},
		{"bwrap: Can't find source path /home/alice/.config/symphony/sandbox/bin", "bwrap: Can't find source path ~/.config/symphony/sandbox/bin"},
		{"/HOME/User/path", "~/path"}, // case-insensitive
		{"no path here", "no path here"},
	}
	for _, tc := range cases {
		got := redactStderr(tc.input)
		assert.Equal(t, tc.want, got, "input: %q", tc.input)
	}
}

func TestRedactStderr_TokenAssignment(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"GH_TOKEN=ghp_secretvalue", "GH_TOKEN=***"},
		{"GH_TOKEN: ghp_secret", "GH_TOKEN: ***"},
		{"MY_PAT = somevalue", "MY_PAT = ***"},
		{"SANDBOX_SECRET=hunter2", "SANDBOX_SECRET=***"},
		{"API_KEY=12345", "API_KEY=***"},
		// variable name without separator must NOT be redacted
		{"GH_TOKEN is required", "GH_TOKEN is required"},
		{"no secrets here", "no secrets here"},
	}
	for _, tc := range cases {
		got := redactStderr(tc.input)
		assert.Equal(t, tc.want, got, "input: %q", tc.input)
	}
}

func TestRedactStderr_Combined(t *testing.T) {
	input := "exec /home/bob/.local/bin/bwrap with GH_TOKEN=ghp_abc123"
	got := redactStderr(input)
	assert.NotContains(t, got, "/home/bob")
	assert.NotContains(t, got, "ghp_abc123")
	assert.Contains(t, got, "~")
	assert.Contains(t, got, "GH_TOKEN=***")
}

// --- readStderrTail tests ---

func TestReadStderrTail_EmptyFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr-*.log")
	require.NoError(t, err)
	_ = f.Close()
	got := readStderrTail(f.Name())
	assert.Equal(t, "", got)
}

func TestReadStderrTail_MissingFile(t *testing.T) {
	got := readStderrTail(filepath.Join(t.TempDir(), "nonexistent.log"))
	assert.Equal(t, "", got)
}

func TestReadStderrTail_FewerThanMaxLines(t *testing.T) {
	content := "line1\nline2\nline3"
	f := writeTempLog(t, content)
	got := readStderrTail(f)
	assert.Equal(t, content, got)
}

func TestReadStderrTail_TruncatesToMaxLines(t *testing.T) {
	// Write stderrTailMaxLines+10 lines.
	var sb strings.Builder
	for i := range stderrTailMaxLines + 10 {
		sb.WriteString("line\n")
		_ = i
	}
	f := writeTempLog(t, sb.String())
	got := readStderrTail(f)
	lines := strings.Split(got, "\n")
	assert.LessOrEqual(t, len(lines), stderrTailMaxLines,
		"expected at most %d lines, got %d", stderrTailMaxLines, len(lines))
}

func TestReadStderrTail_TruncatesToMaxBytes(t *testing.T) {
	// Write a file larger than stderrTailMaxBytes.
	content := strings.Repeat("a", stderrTailMaxBytes+100)
	f := writeTempLog(t, content)
	got := readStderrTail(f)
	assert.LessOrEqual(t, len(got), stderrTailMaxBytes)
}

func writeTempLog(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr-*.log")
	require.NoError(t, err)
	_, err = f.WriteString(content)
	require.NoError(t, err)
	_ = f.Close()
	return f.Name()
}

// --- watchForEarlyDeath integration tests ---

// writeExitScript writes a /bin/sh script that exits immediately with the
// given exit code and outputs msg to stderr before exiting.
func writeExitScript(t *testing.T, exitCode int, stderrMsg string) string {
	t.Helper()
	script := "#!/bin/sh\n"
	if stderrMsg != "" {
		script += "echo '" + stderrMsg + "' >&2\n"
	}
	if exitCode != 0 {
		script += "exit 1\n"
	} else {
		script += "exit 0\n"
	}
	path := filepath.Join(t.TempDir(), "exit-script.sh")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// newTestClaudeProcessFromScript starts a short-lived process from a script
// path. stderr is written to stderrPath so watchForEarlyDeath can read it.
func newTestClaudeProcessFromScript(t *testing.T, scriptPath, stderrPath string) *claudeProcess {
	t.Helper()
	stderrFile, err := os.Create(stderrPath)
	require.NoError(t, err)

	cmd := exec.Command("/bin/sh", scriptPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderrFile

	cp, err := newClaudeProcess(cmd, stderrFile, "")
	require.NoError(t, err)
	return cp
}

func TestWatchForEarlyDeath_RecordsEventOnNonZeroExit(t *testing.T) {
	store := openTestStore(t)
	rec := sysevent.NewRecorder(store)

	dir := t.TempDir()
	stderrPath := filepath.Join(dir, "stderr.log")
	script := writeExitScript(t, 1, "bwrap: Can't find source path /home/user/sandbox/bin")

	key := Key{Owner: "owner", Repo: "repo", IssueNumber: 42, Phase: PhaseQA}
	cp := newTestClaudeProcessFromScript(t, script, stderrPath)
	// Process exits immediately; let it die before calling watch.
	<-cp.waitDone

	ctx := context.Background()
	// Call synchronously by passing an already-dead process; the goroutine
	// will detect the closed waitDone channel immediately.
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchForEarlyDeath(ctx, key, cp, stderrPath, rec)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("watchForEarlyDeath did not return within 3s")
	}

	rows := listSysEventsPool(t, store)
	require.Len(t, rows, 1, "expected exactly one died_early event")
	ev := rows[0]
	assert.Equal(t, OpPoolSpawnDiedEarly, ev.Op)
	assert.Equal(t, sysevent.PhaseError, ev.Phase)
	assert.Equal(t, "ERROR", ev.Level)
	assert.Equal(t, "owner/repo", ev.TargetRepo)
	require.NotNil(t, ev.TargetNumber)
	assert.Equal(t, int64(42), *ev.TargetNumber)
	assert.NotEmpty(t, ev.Attrs)
	// Redaction: host path must not appear in attrs.
	assert.NotContains(t, ev.Attrs, "/home/user", "host path must be redacted")
	assert.Contains(t, ev.Attrs, "stderr_tail")
	assert.Contains(t, ev.Attrs, "exit_code")
}

func TestWatchForEarlyDeath_NoEventOnZeroExit(t *testing.T) {
	store := openTestStore(t)
	rec := sysevent.NewRecorder(store)

	dir := t.TempDir()
	stderrPath := filepath.Join(dir, "stderr.log")
	script := writeExitScript(t, 0, "")

	key := Key{Owner: "owner", Repo: "repo", IssueNumber: 1, Phase: PhaseQA}
	cp := newTestClaudeProcessFromScript(t, script, stderrPath)
	<-cp.waitDone

	done := make(chan struct{})
	go func() {
		defer close(done)
		watchForEarlyDeath(context.Background(), key, cp, stderrPath, rec)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("watchForEarlyDeath did not return")
	}

	rows := listSysEventsPool(t, store)
	assert.Empty(t, rows, "no event expected for clean exit")
}

func TestWatchForEarlyDeath_NoEventWhenProcessLives(t *testing.T) {
	store := openTestStore(t)
	rec := sysevent.NewRecorder(store)

	// Use the existing fake-claude helper — it lives until stdin closes.
	script := writeFakeClaude(t, false)
	dir := t.TempDir()
	stderrPath := filepath.Join(dir, "stderr.log")

	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	cp := newTestClaudeProcessFromScript(t, script, stderrPath)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = cp.Close(ctx, 2*time.Second)
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		watchForEarlyDeath(context.Background(), key, cp, stderrPath, rec)
	}()
	select {
	case <-done:
	case <-time.After(earlyDeathThreshold + 500*time.Millisecond):
		t.Fatal("watchForEarlyDeath did not return after threshold")
	}

	rows := listSysEventsPool(t, store)
	assert.Empty(t, rows, "no event expected when process survives threshold")
}

func TestWatchForEarlyDeath_NilRecorderIsNoop(t *testing.T) {
	// Should return immediately without panicking.
	dir := t.TempDir()
	stderrPath := filepath.Join(dir, "stderr.log")
	script := writeExitScript(t, 1, "error")
	key := Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}
	cp := newTestClaudeProcessFromScript(t, script, stderrPath)
	<-cp.waitDone

	done := make(chan struct{})
	go func() {
		defer close(done)
		watchForEarlyDeath(context.Background(), key, cp, stderrPath, nil)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("watchForEarlyDeath with nil recorder should return immediately")
	}
}
