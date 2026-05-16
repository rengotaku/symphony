package runner

import (
	"strings"
	"testing"

	"symphony/internal/config"
)

func testPatternCfg(window, minMatch int) config.RunnerConfig {
	cfg := testRunnerCfg()
	cfg.PatternExploreWindow = window
	cfg.PatternExploreMinMatch = minMatch
	return cfg
}

func TestPatternMonitor_ExploreLoop_triggered(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(5, 3))

	// Fill window with 5 Bash search commands → ExploreLoop fires on the 5th
	cmds := []string{"which node", "which npm", "find /usr -name node", "type node", "whereis node"}
	var det patternDetection
	for _, cmd := range cmds {
		det = pm.record("Bash", cmd)
	}
	if !det.ExploreLoop {
		t.Error("expected ExploreLoop to fire after filling window with search commands")
	}
}

func TestPatternMonitor_ExploreLoop_resetByWriteEdit(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(5, 3))

	// 4 search commands then a Write → should not trigger
	for i := 0; i < 4; i++ {
		pm.record("Bash", "which node")
	}
	det := pm.record("Write", "")
	if det.ExploreLoop {
		t.Error("ExploreLoop must not fire when Write is in the window")
	}
}

func TestPatternMonitor_ExploreLoop_risingEdgeOnly(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(3, 2))

	// Trigger first time
	pm.record("Bash", "which node")
	pm.record("Bash", "find / -name node")
	det := pm.record("Bash", "type npm")
	if !det.ExploreLoop {
		t.Fatal("expected ExploreLoop on first trigger")
	}

	// Next call — still in loop but must NOT re-fire
	det = pm.record("Bash", "whereis node")
	if det.ExploreLoop {
		t.Error("ExploreLoop must not re-fire on subsequent calls while still active")
	}
}

func TestPatternMonitor_ExploreLoop_belowMinMatch(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(5, 4))

	// Only 3 search commands out of 5 (2 are non-search Bash)
	pm.record("Bash", "go build ./...")
	pm.record("Bash", "go test ./...")
	pm.record("Bash", "which node")
	pm.record("Bash", "find . -name '*.go'")
	det := pm.record("Bash", "ls -la")
	if det.ExploreLoop {
		t.Error("ExploreLoop must not fire when search count < minMatch")
	}
}

func TestPatternMonitor_NoCodeChange_triggered(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(4, 3))

	// 4 Bash-only calls → NoCodeChange fires on the 4th
	pm.record("Bash", "go build ./...")
	pm.record("Bash", "go test ./...")
	pm.record("Bash", "ls -la")
	det := pm.record("Bash", "cat go.mod")
	if !det.NoCodeChange {
		t.Error("expected NoCodeChange to fire after filling window with Bash-only calls")
	}
}

func TestPatternMonitor_NoCodeChange_notTriggeredWithRead(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(4, 3))

	pm.record("Bash", "go build ./...")
	pm.record("Read", "")
	pm.record("Bash", "go test ./...")
	det := pm.record("Bash", "ls -la")
	if det.NoCodeChange {
		t.Error("NoCodeChange must not fire when non-Bash tools are in the window")
	}
}

func TestPatternMonitor_NoCodeChange_risingEdgeOnly(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(3, 2))

	pm.record("Bash", "a")
	pm.record("Bash", "b")
	det := pm.record("Bash", "c")
	if !det.NoCodeChange {
		t.Fatal("expected NoCodeChange on first trigger")
	}

	det = pm.record("Bash", "d")
	if det.NoCodeChange {
		t.Error("NoCodeChange must not re-fire while still active")
	}
}

func TestPatternMonitor_WindowNotFull_noDetection(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(10, 3))

	for i := 0; i < 9; i++ {
		det := pm.record("Bash", "which node")
		if det.ExploreLoop || det.NoCodeChange {
			t.Errorf("should not detect any pattern before window is full (i=%d)", i)
		}
	}
}

func TestPatternMonitor_SlidingWindow_evictsOldEntries(t *testing.T) {
	pm := newPatternMonitor(testPatternCfg(3, 2))

	// Fill with search commands (triggers NoCodeChange + ExploreLoop)
	pm.record("Bash", "which node")
	pm.record("Bash", "find . -name node")
	pm.record("Bash", "type npm")

	// Now add a Write → evicts oldest entry; window = [find, type, Write] → no ExploreLoop
	det := pm.record("Write", "")
	if det.ExploreLoop {
		t.Error("ExploreLoop must not fire after Write enters window")
	}
	if pm.exploreLoopActive {
		t.Error("exploreLoopActive must be false after Write enters window")
	}
}

func TestExtractBashCommand(t *testing.T) {
	cases := []struct {
		json string
		want string
	}{
		{`{"command":"ls -la","description":"list"}`, "ls -la"},
		{`{"command":"which node"}`, "which node"},
		{`{}`, ""},
		{`null`, ""},
		{`invalid`, ""},
	}
	for _, tc := range cases {
		got := extractBashCommand([]byte(tc.json))
		if got != tc.want {
			t.Errorf("extractBashCommand(%s) = %q, want %q", tc.json, got, tc.want)
		}
	}
}

func TestCountModifiedFiles_cleanDir(t *testing.T) {
	// In a freshly created temp dir (not a git repo) we expect 0.
	// countModifiedFiles returns 0 on git error, so this still covers the function.
	n := countModifiedFiles(t.TempDir())
	if n != 0 {
		t.Errorf("expected 0 for non-git dir, got %d", n)
	}
}

func TestFormatFailureComment_includesModifiedFiles(t *testing.T) {
	body := formatFailureComment(1, killCauseHeartbeat, nil, 3, 1, 2, 0)
	if !strings.Contains(body, "Files modified: `3`") {
		t.Errorf("expected Files modified: 3 in body, got:\n%s", body)
	}
}

func TestFormatFailureComment_modifiedFilesZero(t *testing.T) {
	body := formatFailureComment(137, killCauseHeartbeat, nil, 0, 1, 2, 0)
	if !strings.Contains(body, "Files modified: `0`") {
		t.Errorf("expected Files modified: 0 in body, got:\n%s", body)
	}
}
