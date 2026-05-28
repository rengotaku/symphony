package pool

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"time"

	"symphony/internal/sysevent"
)

const (
	// earlyDeathThreshold is the window within which a process exit with
	// non-zero exit code is considered an "early death" worth recording.
	earlyDeathThreshold = 1 * time.Second

	stderrTailMaxLines = 50
	stderrTailMaxBytes = 8 * 1024 // 8 KB

	// OpPoolSpawnDiedEarly is the sys_events op key for early pool death.
	OpPoolSpawnDiedEarly = "pool.spawn.died_early"
)

// diedEarlyHomePattern and diedEarlyTokenPattern match the same leak surfaces
// as bot.SanitizeLeak. Duplicated here to keep the pool package free of the
// bot import cycle (bot → pool → bot).
var (
	diedEarlyHomePattern  = regexp.MustCompile(`(?i)/home/[^/\s]+`)
	diedEarlyTokenPattern = regexp.MustCompile(`([A-Z][A-Z_]*_(?:TOKEN|PAT|SECRET|KEY))(\s*[=:]\s*)(\S+)`)
)

// redactStderr replaces host home-directory paths and secret token assignments
// in s with safe placeholders before the text is stored in sys_events.
func redactStderr(s string) string {
	s = diedEarlyHomePattern.ReplaceAllString(s, "~")
	s = diedEarlyTokenPattern.ReplaceAllStringFunc(s, func(m string) string {
		sub := diedEarlyTokenPattern.FindStringSubmatch(m)
		return sub[1] + sub[2] + "***"
	})
	return s
}

// readStderrTail reads the last stderrTailMaxLines lines (or stderrTailMaxBytes,
// whichever limit is reached first) from path. Returns "" on any I/O error
// so callers can record whatever is available.
func readStderrTail(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // path is daemon-controlled
	if err != nil {
		return ""
	}
	// Apply byte cap on the raw data first so the line split works on a
	// bounded region.
	if len(data) > stderrTailMaxBytes {
		data = data[len(data)-stderrTailMaxBytes:]
	}
	lines := bytes.Split(data, []byte("\n"))
	// Drop the trailing empty element produced by a final newline.
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > stderrTailMaxLines {
		lines = lines[len(lines)-stderrTailMaxLines:]
	}
	return string(bytes.Join(lines, []byte("\n")))
}

// watchForEarlyDeath monitors cp for an early death (exit within
// earlyDeathThreshold with non-zero exit code). When detected, it reads the
// stderr log at stderrLogPath, redacts sensitive paths/tokens, and records a
// pool.spawn.died_early event via sysRec so operators can see the root cause
// in System Log without tailing the per-pool log file.
//
// Runs as a goroutine; returns after earlyDeathThreshold regardless of
// outcome.
func watchForEarlyDeath(ctx context.Context, key Key, cp *claudeProcess, stderrLogPath string, sysRec *sysevent.Recorder) {
	if sysRec == nil {
		return
	}
	spawnedAt := time.Now()
	timer := time.NewTimer(earlyDeathThreshold)
	defer timer.Stop()

	select {
	case <-cp.waitDone:
		// Process exited — fall through to check whether it was unhealthy.
	case <-timer.C:
		return // Survived the threshold — not an early death.
	}

	exitCode := int(cp.exitCode.Load())
	if exitCode == 0 {
		return // Clean exit is not an error condition.
	}

	elapsed := time.Since(spawnedAt)
	tail := redactStderr(readStderrTail(stderrLogPath))

	attrsMap := map[string]any{
		"exit_code":   exitCode,
		"elapsed_ms":  elapsed.Milliseconds(),
		"stderr_tail": tail,
	}
	attrsJSON, _ := json.Marshal(attrsMap)

	tn := int64(key.IssueNumber)
	sysRec.RecordPoint(
		ctx,
		OpPoolSpawnDiedEarly,
		sysevent.ScopeDaemon,
		key.Owner+"/"+key.Repo,
		&tn,
		elapsed.Milliseconds(),
		"ERROR",
		"pool process died within 1s of spawn",
		string(attrsJSON),
	)
}
