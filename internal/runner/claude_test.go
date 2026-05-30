package runner

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"symphony/internal/config"
)

// testRunnerCfg returns a RunnerConfig matching the legacy hard-coded defaults
// so heartbeat-threshold tests stay readable without repeating the values.
func testRunnerCfg() config.RunnerConfig {
	return config.RunnerConfig{
		ClaudeTimeout:          30 * time.Minute,
		IdleTimeout:            5 * time.Minute,
		ToolIdleTimeout:        15 * time.Minute,
		HeartbeatCheckInterval: 30 * time.Second,
		RateLimitMaxWait:       10 * time.Minute,
	}
}

// TestProcessGroupKill verifies that killing the process group terminates child processes
// that would otherwise survive killing only the parent process.
func TestProcessGroupKill(t *testing.T) {
	// Start a shell that spawns a child sleep; the child would outlive the parent
	// if only the parent were killed. With process-group kill, both must die.
	cmd := exec.Command("sh", "-c", "sleep 60 & sleep 60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("getpgid: %v", err)
	}

	// Send SIGKILL to the entire process group.
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill group: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case <-done:
		// Process exited as expected.
	case <-time.After(3 * time.Second):
		t.Fatal("process group not killed within 3 seconds")
	}
}

func TestDetermineCause_heartbeatKilled(t *testing.T) {
	// Simulate a process killed by SIGKILL with heartbeatKilled=true.
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = cmd.Process.Kill()
	err := cmd.Wait()

	cause := determineCause(err, true, false)
	if cause != killCauseHeartbeat {
		t.Errorf("expected heartbeat_killed, got %q", cause)
	}
}

func TestDetermineCause_timeout(t *testing.T) {
	// Simulate exit code 124 (timeout(1) behaviour) without heartbeatKilled.
	err := exec.Command("timeout", "0.01s", "sleep", "60").Run()
	if err == nil {
		t.Fatal("expected non-nil error from timeout command")
	}

	cause := determineCause(err, false, false)
	if cause != killCauseTimeout {
		t.Errorf("expected timeout, got %q (err: %v)", cause, err)
	}
}

func TestDetermineCause_runtimeError(t *testing.T) {
	// A process that exits with non-zero, non-124 code and heartbeatKilled=false.
	cmd := exec.Command("sh", "-c", "exit 1")
	err := cmd.Run()

	cause := determineCause(err, false, false)
	if cause != killCauseRuntime {
		t.Errorf("expected runtime_error, got %q", cause)
	}
}

func TestDetermineCause_heartbeatButNoSignal(t *testing.T) {
	// heartbeatKilled=true but process exited via timeout (exit 124), not SIGKILL.
	// This covers "watchdog fired but timeout got there first".
	err := exec.Command("timeout", "0.01s", "sleep", "60").Run()
	if err == nil {
		t.Fatal("expected non-nil error from timeout command")
	}

	cause := determineCause(err, true, false)
	if cause != killCauseTimeout {
		t.Errorf("expected timeout (heartbeat fired but not signaled), got %q", cause)
	}
}

func TestDetermineCause_rateLimitExceeded(t *testing.T) {
	// rateLimitExceeded must take precedence over heartbeatKilled / timeout.
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = cmd.Process.Kill()
	err := cmd.Wait()

	cause := determineCause(err, true, true)
	if cause != killCauseRateLimitExceeded {
		t.Errorf("expected rate_limit_exceeded, got %q", cause)
	}
}

func TestEvaluateRateLimit(t *testing.T) {
	now := time.Now()
	maxWait := 10 * time.Minute

	tests := []struct {
		name string
		rl   *rateLimitInfo
		want rateLimitAction
	}{
		{"nil", nil, rateLimitActionNone},
		{
			"allowed (no-op even if resetsAt far)",
			&rateLimitInfo{Status: "allowed", ResetsAt: now.Add(time.Hour).Unix()},
			rateLimitActionNone,
		},
		{
			"allowed_warning (no-op)",
			&rateLimitInfo{Status: "allowed_warning", ResetsAt: now.Add(time.Hour).Unix()},
			rateLimitActionNone,
		},
		{
			"unknown status (no-op, fail-safe)",
			&rateLimitInfo{Status: "throttled", ResetsAt: now.Add(time.Hour).Unix()},
			rateLimitActionNone,
		},
		{
			"rejected within threshold",
			&rateLimitInfo{Status: "rejected", ResetsAt: now.Add(5 * time.Minute).Unix()},
			rateLimitActionWait,
		},
		{
			"rejected exactly at threshold (boundary: wait, not fail)",
			&rateLimitInfo{Status: "rejected", ResetsAt: now.Add(maxWait).Unix()},
			rateLimitActionWait,
		},
		{
			"rejected over threshold",
			&rateLimitInfo{Status: "rejected", ResetsAt: now.Add(15 * time.Minute).Unix()},
			rateLimitActionGracefulFail,
		},
		{
			"rejected with past resetsAt (already reset)",
			&rateLimitInfo{Status: "rejected", ResetsAt: now.Add(-time.Minute).Unix()},
			rateLimitActionWait,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evaluateRateLimit(tt.rl, now, maxWait)
			if got != tt.want {
				t.Errorf("evaluateRateLimit(%+v) = %v, want %v", tt.rl, got, tt.want)
			}
		})
	}
}

func TestExtractToolTransitions(t *testing.T) {
	tests := []struct {
		name        string
		event       *streamEvent
		wantAdded   []string
		wantRemoved []string
	}{
		{"nil event", nil, nil, nil},
		{
			"assistant with no message",
			&streamEvent{Type: "assistant"},
			nil, nil,
		},
		{
			"assistant with single tool_use",
			&streamEvent{Type: "assistant", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "text"},
				{Type: "tool_use", ID: "toolu_1"},
			}}},
			[]string{"toolu_1"}, nil,
		},
		{
			"assistant with multiple parallel tool_use",
			&streamEvent{Type: "assistant", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_use", ID: "toolu_a"},
				{Type: "tool_use", ID: "toolu_b"},
			}}},
			[]string{"toolu_a", "toolu_b"}, nil,
		},
		{
			"assistant tool_use with empty ID is ignored",
			&streamEvent{Type: "assistant", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_use"},
			}}},
			nil, nil,
		},
		{
			"user with tool_result",
			&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_result", ToolUseID: "toolu_1"},
			}}},
			nil, []string{"toolu_1"},
		},
		{
			"user with multiple tool_results",
			&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_result", ToolUseID: "toolu_a"},
				{Type: "tool_result", ToolUseID: "toolu_b"},
			}}},
			nil, []string{"toolu_a", "toolu_b"},
		},
		{
			"user tool_result with empty id is ignored",
			&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_result"},
			}}},
			nil, nil,
		},
		{
			"unrelated event type (result)",
			&streamEvent{Type: "result", Message: &streamMessage{Content: []streamContentBlock{
				{Type: "tool_use", ID: "toolu_x"},
			}}},
			nil, nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			added, removed := extractToolTransitions(tt.event)
			if !equalStringSlices(added, tt.wantAdded) {
				t.Errorf("added = %v, want %v", added, tt.wantAdded)
			}
			if !equalStringSlices(removed, tt.wantRemoved) {
				t.Errorf("removed = %v, want %v", removed, tt.wantRemoved)
			}
		})
	}
}

func TestCurrentIdleThreshold(t *testing.T) {
	cfg := testRunnerCfg()
	if got := currentIdleThreshold(cfg, 0); got != cfg.IdleTimeout {
		t.Errorf("inFlight=0: got %v, want %v", got, cfg.IdleTimeout)
	}
	if got := currentIdleThreshold(cfg, 1); got != cfg.ToolIdleTimeout {
		t.Errorf("inFlight=1: got %v, want %v", got, cfg.ToolIdleTimeout)
	}
	if got := currentIdleThreshold(cfg, 5); got != cfg.ToolIdleTimeout {
		t.Errorf("inFlight=5: got %v, want %v", got, cfg.ToolIdleTimeout)
	}
}

func TestToolTrackingLifecycle_serialThenParallel(t *testing.T) {
	// Simulate a full assistant→user→assistant→user lifecycle including a
	// parallel-tool assistant event in the middle. The map should drain back
	// to empty only after every tool_use_id has been resolved.
	cfg := testRunnerCfg()
	inFlight := make(map[string]struct{})

	apply := func(ev *streamEvent) {
		added, removed := extractToolTransitions(ev)
		for _, id := range added {
			inFlight[id] = struct{}{}
		}
		for _, id := range removed {
			delete(inFlight, id)
		}
	}

	apply(&streamEvent{Type: "assistant", Message: &streamMessage{Content: []streamContentBlock{
		{Type: "tool_use", ID: "t1"},
	}}})
	if len(inFlight) != 1 {
		t.Fatalf("after first tool_use: len=%d, want 1", len(inFlight))
	}
	if currentIdleThreshold(cfg, len(inFlight)) != cfg.ToolIdleTimeout {
		t.Errorf("threshold should switch to ToolIdleTimeout while tool in flight")
	}

	apply(&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
		{Type: "tool_result", ToolUseID: "t1"},
	}}})
	if len(inFlight) != 0 {
		t.Fatalf("after tool_result: len=%d, want 0", len(inFlight))
	}
	if currentIdleThreshold(cfg, len(inFlight)) != cfg.IdleTimeout {
		t.Errorf("threshold should revert to IdleTimeout after tool completes")
	}

	apply(&streamEvent{Type: "assistant", Message: &streamMessage{Content: []streamContentBlock{
		{Type: "tool_use", ID: "t2"},
		{Type: "tool_use", ID: "t3"},
	}}})
	if len(inFlight) != 2 {
		t.Fatalf("after parallel tool_use: len=%d, want 2", len(inFlight))
	}

	apply(&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
		{Type: "tool_result", ToolUseID: "t2"},
	}}})
	if len(inFlight) != 1 {
		t.Errorf("after first parallel tool_result: len=%d, want 1", len(inFlight))
	}
	if currentIdleThreshold(cfg, len(inFlight)) != cfg.ToolIdleTimeout {
		t.Errorf("threshold must stay relaxed while one tool is still in flight")
	}

	apply(&streamEvent{Type: "user", Message: &streamMessage{Content: []streamContentBlock{
		{Type: "tool_result", ToolUseID: "t3"},
	}}})
	if len(inFlight) != 0 {
		t.Errorf("after final tool_result: len=%d, want 0", len(inFlight))
	}
}

func TestIsPushCommand(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want bool
	}{
		{"git push", "git push origin feat/issue-1", true},
		{"git push --force", "git push --force-with-lease", true},
		{"gh pr create", "gh pr create --title 'feat' --body ''", true},
		{"git push with wrapper", "cd /repo && git push origin HEAD", true},
		{"gh pr create with flags", "gh pr create --draft --repo foo/bar", true},
		{"git commit", "git commit -m 'fix'", false},
		{"gh pr list", "gh pr list --head feat/issue-1", false},
		{"git status", "git status", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPushCommand(tt.cmd); got != tt.want {
				t.Errorf("isPushCommand(%q) = %v, want %v", tt.cmd, got, tt.want)
			}
		})
	}
}

func TestComputeKillDeadline(t *testing.T) {
	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute

	t.Run("no grace: deadline is lastActivity+threshold", func(t *testing.T) {
		got := computeKillDeadline(base, threshold, time.Time{})
		want := base.Add(threshold)
		if !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("grace before threshold: threshold wins", func(t *testing.T) {
		graceUntil := base.Add(2 * time.Minute) // earlier than threshold deadline
		got := computeKillDeadline(base, threshold, graceUntil)
		want := base.Add(threshold) // threshold is later
		if !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("grace after threshold: grace wins", func(t *testing.T) {
		graceUntil := base.Add(10 * time.Minute) // later than threshold deadline
		got := computeKillDeadline(base, threshold, graceUntil)
		if !got.Equal(graceUntil) {
			t.Errorf("got %v, want %v", got, graceUntil)
		}
	})

	t.Run("grace exactly at threshold: threshold returned (no After)", func(t *testing.T) {
		graceUntil := base.Add(threshold) // same as threshold deadline
		got := computeKillDeadline(base, threshold, graceUntil)
		want := base.Add(threshold)
		if !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("zero grace value: always falls back to threshold", func(t *testing.T) {
		got := computeKillDeadline(base, threshold, time.Time{})
		want := base.Add(threshold)
		if !got.Equal(want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFormatFailureComment_causeHeartbeat(t *testing.T) {
	body := formatFailureComment(137, killCauseHeartbeat, nil, 0, 1, 2, 0)
	if !strings.Contains(body, "heartbeat_killed") {
		t.Errorf("expected heartbeat_killed in comment, got:\n%s", body)
	}
}

func TestFormatFailureComment_causeTimeout(t *testing.T) {
	body := formatFailureComment(124, killCauseTimeout, nil, 0, 1, 2, 0)
	if !strings.Contains(body, "timeout") {
		t.Errorf("expected timeout in comment, got:\n%s", body)
	}
}

func TestFormatFailureComment_causeRateLimitExceeded(t *testing.T) {
	body := formatFailureComment(1, killCauseRateLimitExceeded, nil, 0, 1, 2, 0)
	if !strings.Contains(body, "rate_limit_exceeded") {
		t.Errorf("expected rate_limit_exceeded in comment, got:\n%s", body)
	}
}

func TestHeartbeatPhase(t *testing.T) {
	tests := []struct {
		name       string
		totalTools int
		hasWrite   bool
		apiCalls   int
		want       string
	}{
		{"no activity", 0, false, 0, "idle"},
		{"api only", 0, false, 3, "thinking"},
		{"tools no write", 5, false, 3, "reading"},
		{"write takes precedence", 5, true, 3, "writing"},
		{"write even with no other tools", 0, true, 0, "writing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := heartbeatPhase(tc.totalTools, tc.hasWrite, tc.apiCalls)
			if got != tc.want {
				t.Errorf("heartbeatPhase(%d, %v, %d) = %q, want %q",
					tc.totalTools, tc.hasWrite, tc.apiCalls, got, tc.want)
			}
		})
	}
}

func TestIsWriteTool(t *testing.T) {
	writingTools := []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}
	for _, name := range writingTools {
		if !isWriteTool(name) {
			t.Errorf("isWriteTool(%q) should be true", name)
		}
	}
	readingTools := []string{"Read", "Bash", "Glob", "Grep", "Agent"}
	for _, name := range readingTools {
		if isWriteTool(name) {
			t.Errorf("isWriteTool(%q) should be false", name)
		}
	}
}

// TestParseOpenIssuePRs_MatchingBranch verifies that parseOpenIssuePRs returns
// the first PR whose head branch starts with the given prefix.
func TestParseOpenIssuePRs_MatchingBranch(t *testing.T) {
	json := []byte(`[
		{"url":"https://github.com/owner/repo/pull/10","headRefName":"feat/issue-467-b2ea8338"},
		{"url":"https://github.com/owner/repo/pull/11","headRefName":"feat/issue-999-aabbccdd"}
	]`)
	gotURL, gotBranch := parseOpenIssuePRs(json, "feat/issue-467-")
	if gotURL != "https://github.com/owner/repo/pull/10" {
		t.Errorf("prURL = %q, want %q", gotURL, "https://github.com/owner/repo/pull/10")
	}
	if gotBranch != "feat/issue-467-b2ea8338" {
		t.Errorf("branch = %q, want %q", gotBranch, "feat/issue-467-b2ea8338")
	}
}

// TestParseOpenIssuePRs_NoMatch verifies that ("","") is returned when no PR
// head branch matches the prefix.
func TestParseOpenIssuePRs_NoMatch(t *testing.T) {
	json := []byte(`[
		{"url":"https://github.com/owner/repo/pull/11","headRefName":"feat/issue-999-aabbccdd"}
	]`)
	gotURL, gotBranch := parseOpenIssuePRs(json, "feat/issue-467-")
	if gotURL != "" || gotBranch != "" {
		t.Errorf("got (%q, %q), want (\"\", \"\")", gotURL, gotBranch)
	}
}

// TestParseOpenIssuePRs_EmptyList verifies that ("","") is returned when the
// PR list is empty.
func TestParseOpenIssuePRs_EmptyList(t *testing.T) {
	gotURL, gotBranch := parseOpenIssuePRs([]byte(`[]`), "feat/issue-467-")
	if gotURL != "" || gotBranch != "" {
		t.Errorf("got (%q, %q), want (\"\", \"\")", gotURL, gotBranch)
	}
}

// TestParseOpenIssuePRs_MalformedJSON verifies that malformed JSON returns ("","").
func TestParseOpenIssuePRs_MalformedJSON(t *testing.T) {
	gotURL, gotBranch := parseOpenIssuePRs([]byte(`not json`), "feat/issue-467-")
	if gotURL != "" || gotBranch != "" {
		t.Errorf("got (%q, %q), want (\"\", \"\")", gotURL, gotBranch)
	}
}

// TestParseOpenIssuePRs_ReturnsFirstMatch verifies that when multiple PRs match
// the prefix the first one is returned (so a deterministic choice is made).
func TestParseOpenIssuePRs_ReturnsFirstMatch(t *testing.T) {
	json := []byte(`[
		{"url":"https://github.com/owner/repo/pull/10","headRefName":"feat/issue-467-aaaa1111"},
		{"url":"https://github.com/owner/repo/pull/12","headRefName":"feat/issue-467-bbbb2222"}
	]`)
	gotURL, gotBranch := parseOpenIssuePRs(json, "feat/issue-467-")
	if gotURL != "https://github.com/owner/repo/pull/10" {
		t.Errorf("prURL = %q, want first match", gotURL)
	}
	if gotBranch != "feat/issue-467-aaaa1111" {
		t.Errorf("branch = %q, want first match", gotBranch)
	}
}
