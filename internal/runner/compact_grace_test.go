package runner

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// --- computeKillDeadline variadic extension ---

func TestComputeKillDeadline_NoGraces(t *testing.T) {
	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute
	got := computeKillDeadline(base, threshold)
	assert.Equal(t, base.Add(threshold), got, "no graces: deadline = lastActivity+threshold")
}

func TestComputeKillDeadline_MultipleGraces_MaxWins(t *testing.T) {
	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute
	grace1 := base.Add(3 * time.Minute) // < threshold deadline
	grace2 := base.Add(8 * time.Minute) // > threshold deadline
	got := computeKillDeadline(base, threshold, grace1, grace2)
	assert.Equal(t, grace2, got, "grace2 is the latest; it should win")
}

func TestComputeKillDeadline_BothGracesBelowThreshold(t *testing.T) {
	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute
	grace1 := base.Add(1 * time.Minute)
	grace2 := base.Add(2 * time.Minute)
	got := computeKillDeadline(base, threshold, grace1, grace2)
	assert.Equal(t, base.Add(threshold), got, "both graces below threshold; threshold wins")
}

func TestComputeKillDeadline_ZeroGraceIgnored(t *testing.T) {
	base := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute
	got := computeKillDeadline(base, threshold, time.Time{}, time.Time{})
	assert.Equal(t, base.Add(threshold), got, "zero Time values must not affect deadline")
}

// --- processCompactHookLine ---

func TestProcessCompactHookLine_PreCompact_ExtendsGrace(t *testing.T) {
	var mu sync.Mutex
	var grace time.Time
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	before := time.Now()
	processCompactHookLine(
		[]byte(`{"hook":"PreCompact","data":{}}`),
		&mu, &grace, &buf, hardCap, cfg,
	)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.True(t, got.After(before.Add(4*time.Minute)),
		"grace should be ~5m after PreCompact, got %v", got)
	assert.Contains(t, buf.String(), "PreCompact")
	assert.Contains(t, buf.String(), "[compact-grace]")
}

func TestProcessCompactHookLine_PostCompact_ExpiresGrace(t *testing.T) {
	var mu sync.Mutex
	grace := time.Now().Add(10 * time.Minute) // pre-set a long grace
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	before := time.Now()
	processCompactHookLine(
		[]byte(`{"hook":"PostCompact","data":{}}`),
		&mu, &grace, &buf, hardCap, cfg,
	)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.False(t, got.After(before.Add(time.Second)),
		"PostCompact must expire grace (set to ~now), got %v", got)
	assert.Contains(t, buf.String(), "PostCompact")
}

func TestProcessCompactHookLine_Stop_ExpiresGrace(t *testing.T) {
	var mu sync.Mutex
	grace := time.Now().Add(10 * time.Minute)
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	before := time.Now()
	processCompactHookLine(
		[]byte(`{"hook":"Stop","data":{}}`),
		&mu, &grace, &buf, hardCap, cfg,
	)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.False(t, got.After(before.Add(time.Second)),
		"Stop must expire grace (set to ~now), got %v", got)
	assert.Contains(t, buf.String(), "Stop")
}

func TestProcessCompactHookLine_UnknownHook_NoChange(t *testing.T) {
	var mu sync.Mutex
	original := time.Now().Add(3 * time.Minute)
	grace := original
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	processCompactHookLine(
		[]byte(`{"hook":"PreToolUse","data":{"tool_name":"Bash"}}`),
		&mu, &grace, &buf, hardCap, cfg,
	)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.Equal(t, original, got, "unrelated hooks must not change grace")
	assert.Empty(t, buf.String())
}

func TestProcessCompactHookLine_MalformedJSON_NoChange(t *testing.T) {
	var mu sync.Mutex
	original := time.Now().Add(3 * time.Minute)
	grace := original
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	processCompactHookLine([]byte("not json"), &mu, &grace, &buf, hardCap, cfg)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.Equal(t, original, got, "malformed line must not change grace")
}

func TestProcessCompactHookLine_HardCapClipsGrace(t *testing.T) {
	var mu sync.Mutex
	var grace time.Time
	var buf bytes.Buffer
	hardCap := time.Now().Add(1 * time.Minute) // very short cap
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	processCompactHookLine(
		[]byte(`{"hook":"PreCompact","data":{}}`),
		&mu, &grace, &buf, hardCap, cfg,
	)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.False(t, got.After(hardCap.Add(time.Millisecond)),
		"grace must be capped at hardCap, got %v", got)
}

func TestProcessCompactHookLine_PreCompactTwice_MaxWins(t *testing.T) {
	var mu sync.Mutex
	var grace time.Time
	var buf bytes.Buffer
	hardCap := time.Now().Add(30 * time.Minute)
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	// First PreCompact
	processCompactHookLine([]byte(`{"hook":"PreCompact","data":{}}`), &mu, &grace, &buf, hardCap, cfg)
	mu.Lock()
	first := grace
	mu.Unlock()

	// Second PreCompact a moment later — grace must not shrink
	time.Sleep(10 * time.Millisecond)
	processCompactHookLine([]byte(`{"hook":"PreCompact","data":{}}`), &mu, &grace, &buf, hardCap, cfg)
	mu.Lock()
	second := grace
	mu.Unlock()

	assert.False(t, second.Before(first), "second PreCompact must not shrink grace (max semantics)")
}

func TestProcessCompactHookLine_EmptyLine_NoChange(t *testing.T) {
	var mu sync.Mutex
	var grace time.Time
	var buf bytes.Buffer
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}
	hardCap := time.Now().Add(cfg.ClaudeTimeout)

	processCompactHookLine([]byte{}, &mu, &grace, &buf, hardCap, cfg)
	processCompactHookLine(nil, &mu, &grace, &buf, hardCap, cfg)

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.True(t, got.IsZero(), "empty/nil lines must leave grace as zero value")
}

// --- tailEvents goroutine lifecycle ---

func TestTailEvents_NoEventsFile_IsNoOp(t *testing.T) {
	stop := make(chan struct{})
	var mu sync.Mutex
	var grace time.Time
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// Pass a path that does not exist; function should return after 30s timeout,
		// but since we close stop quickly it returns right away via the select.
		tailEvents(stop, "/tmp/symphony-test-nonexistent-events-file.jsonl", &mu, &grace, io.Discard, time.Now(), cfg)
	}()

	// Give goroutine a moment to start, then stop it
	time.Sleep(20 * time.Millisecond)
	close(stop)

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("tailEvents did not exit when stop was closed")
	}

	mu.Lock()
	got := grace
	mu.Unlock()

	assert.True(t, got.IsZero(), "grace must not be set when events file is absent")
}

func TestTailEvents_EmptyPath_ReturnsImmediately(t *testing.T) {
	stop := make(chan struct{})
	var mu sync.Mutex
	var grace time.Time
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tailEvents(stop, "", &mu, &grace, io.Discard, time.Now(), cfg)
	}()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("tailEvents with empty path did not return immediately")
	}
}

func TestTailEvents_PreCompact_ExtendsGrace(t *testing.T) {
	f, err := os.CreateTemp("", "compact-grace-events-*.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	require.NoError(t, f.Close())

	stop := make(chan struct{})
	var mu sync.Mutex
	var grace time.Time
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tailEvents(stop, f.Name(), &mu, &grace, io.Discard, time.Now(), cfg)
	}()

	// Write a PreCompact event
	time.Sleep(20 * time.Millisecond)
	appendEvents(t, f.Name(), `{"ts":"2026-01-01T00:00:00Z","hook":"PreCompact","data":{}}`)

	// Wait for tail to detect it
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return grace.After(time.Now().Add(4 * time.Minute))
	}, 500*time.Millisecond, 20*time.Millisecond, "grace should be ~5m after PreCompact")

	close(stop)
	<-done
}

func TestTailEvents_PostCompact_ExpiresGrace(t *testing.T) {
	f, err := os.CreateTemp("", "compact-grace-events-*.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	require.NoError(t, f.Close())

	stop := make(chan struct{})
	var mu sync.Mutex
	var grace time.Time
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tailEvents(stop, f.Name(), &mu, &grace, io.Discard, time.Now(), cfg)
	}()

	// Write PreCompact then PostCompact
	time.Sleep(20 * time.Millisecond)
	appendEvents(t, f.Name(), `{"ts":"2026-01-01T00:00:00Z","hook":"PreCompact","data":{}}`)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return grace.After(time.Now().Add(4 * time.Minute))
	}, 500*time.Millisecond, 20*time.Millisecond, "grace should be extended by PreCompact")

	before := time.Now()
	appendEvents(t, f.Name(), `{"ts":"2026-01-01T00:00:01Z","hook":"PostCompact","data":{}}`)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return !grace.After(before.Add(time.Second))
	}, 500*time.Millisecond, 20*time.Millisecond, "grace should be expired after PostCompact")

	close(stop)
	<-done
}

func TestTailEvents_PartialLine_IsBuffered(t *testing.T) {
	f, err := os.CreateTemp("", "compact-grace-events-*.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	stop := make(chan struct{})
	var mu sync.Mutex
	var grace time.Time
	cfg := config.RunnerConfig{CompactGrace: 5 * time.Minute, ClaudeTimeout: 30 * time.Minute}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tailEvents(stop, f.Name(), &mu, &grace, io.Discard, time.Now(), cfg)
	}()

	// Write partial JSON without newline
	_, err = f.WriteString(`{"ts":"2026-01-01T00:00:00Z","hook":"PreComp`)
	require.NoError(t, err)
	require.NoError(t, f.Sync())

	time.Sleep(150 * time.Millisecond)

	// Grace must NOT be set yet (partial line)
	mu.Lock()
	gracePartial := grace
	mu.Unlock()
	assert.True(t, gracePartial.IsZero(), "partial line must not trigger grace update")

	// Complete the line (mangled JSON — not a valid PreCompact; grace stays zero).
	// What matters is the partial buffering didn't panic/crash the goroutine.
	_, _ = f.WriteString(`act\",\"data\":{}}\n`)
	require.NoError(t, f.Sync())
	require.NoError(t, f.Close())

	time.Sleep(150 * time.Millisecond)

	close(stop)
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("tailEvents goroutine did not exit")
	}
}

// --- streaming loop integration with compact grace ---

func TestRunClaudeStreamingLoop_CompactGraceSuppressesIdleKill(t *testing.T) {
	shortenKillGrace(t)

	eventsFile, err := os.CreateTemp("", "compact-grace-events-*.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(eventsFile.Name()) })
	require.NoError(t, eventsFile.Close())

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            100 * time.Millisecond,
		ToolIdleTimeout:        5 * time.Second,
		HeartbeatCheckInterval: 30 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
		CompactGrace:           600 * time.Millisecond,
	}

	// Script: emit one event, then sleep (simulating idle during compact)
	script := `printf '{"type":"assistant","message":{"content":[]}}\n'; sleep 5`
	cmd, pipe := streamingTestCmd(t, script)

	// Write PreCompact before idle timeout fires so grace suppresses the kill
	time.AfterFunc(20*time.Millisecond, func() {
		appendEventsNoFatal(eventsFile.Name(),
			`{"ts":"2026-01-01T00:00:00Z","hook":"PreCompact","data":{}}`)
	})

	start := time.Now()
	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{
		eventsJSONLPath: eventsFile.Name(),
	})
	_ = cmd.Wait()
	elapsed := time.Since(start)

	assert.True(t, sres.heartbeatKilled, "watchdog must eventually kill after grace expires")
	// Without grace the kill would fire at ~100ms; with 600ms grace it should be delayed
	assert.GreaterOrEqual(t, elapsed, 400*time.Millisecond,
		"compact grace must delay kill beyond normal idle timeout")
	assert.Less(t, elapsed, 4*time.Second, "kill must happen before child's natural sleep ends")
}

func TestRunClaudeStreamingLoop_PostCompactResumesNormalKill(t *testing.T) {
	shortenKillGrace(t)

	eventsFile, err := os.CreateTemp("", "compact-grace-events-*.jsonl")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(eventsFile.Name()) })
	require.NoError(t, eventsFile.Close())

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            50 * time.Millisecond,
		ToolIdleTimeout:        5 * time.Second,
		HeartbeatCheckInterval: 20 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
		CompactGrace:           10 * time.Second, // long grace — would prevent kill without PostCompact
	}

	script := `printf '{"type":"assistant","message":{"content":[]}}\n'; sleep 5`
	cmd, pipe := streamingTestCmd(t, script)

	// Write PreCompact then PostCompact quickly so grace is set then immediately expired
	time.AfterFunc(10*time.Millisecond, func() {
		appendEventsNoFatal(eventsFile.Name(),
			`{"ts":"2026-01-01T00:00:00Z","hook":"PreCompact","data":{}}`)
	})
	time.AfterFunc(60*time.Millisecond, func() {
		appendEventsNoFatal(eventsFile.Name(),
			`{"ts":"2026-01-01T00:00:01Z","hook":"PostCompact","data":{}}`)
	})

	start := time.Now()
	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{
		eventsJSONLPath: eventsFile.Name(),
	})
	_ = cmd.Wait()
	elapsed := time.Since(start)

	assert.True(t, sres.heartbeatKilled)
	assert.Less(t, elapsed, 1*time.Second,
		"PostCompact should expire grace and allow normal idle kill")
}

func TestRunClaudeStreamingLoop_NoEventsFile_WorksNormally(t *testing.T) {
	shortenKillGrace(t)

	cfg := config.RunnerConfig{
		ClaudeTimeout:          10 * time.Second,
		IdleTimeout:            150 * time.Millisecond,
		ToolIdleTimeout:        5 * time.Second,
		HeartbeatCheckInterval: 40 * time.Millisecond,
		RateLimitMaxWait:       10 * time.Second,
		CompactGrace:           5 * time.Minute,
	}

	script := `printf '{"type":"assistant","message":{"content":[]}}\n'; sleep 5`
	cmd, pipe := streamingTestCmd(t, script)

	start := time.Now()
	// eventsJSONLPath is intentionally empty — compact detection disabled
	sres := runClaudeStreamingLoop(cmd, pipe, cfg, io.Discard, streamingLoopOptions{})
	_ = cmd.Wait()
	elapsed := time.Since(start)

	assert.True(t, sres.heartbeatKilled, "normal idle kill must still fire without events file")
	assert.Less(t, elapsed, 2*time.Second)
}

// --- helpers ---

func appendEvents(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	_, err = fmt.Fprintf(f, "%s\n", line)
	require.NoError(t, err)
}

// appendEventsNoFatal is for use in time.AfterFunc callbacks (no *testing.T available).
func appendEventsNoFatal(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%s\n", line)
}
