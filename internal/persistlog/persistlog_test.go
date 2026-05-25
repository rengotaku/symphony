package persistlog_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/persistlog"
)

// fakeClock returns a controllable now() suitable for both Writer and
// Housekeeper. Tests mutate t in place and call its now method.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClockAt(t *testing.T, ts string) *fakeClock {
	t.Helper()
	parsed, err := time.ParseInLocation(time.RFC3339, ts, time.UTC)
	require.NoError(t, err)
	return &fakeClock{t: parsed}
}

// readJSONLLines opens path and returns one JSON-decoded value per line.
// Used by tests to assert appended records survived rotation/round-trip.
func readJSONLLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	return decodeLines(t, f)
}

// readGzippedLines opens path (a .jsonl.gz) and returns one JSON value
// per line.
func readGzippedLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	gr, err := gzip.NewReader(f)
	require.NoError(t, err)
	defer func() { _ = gr.Close() }()
	return decodeLines(t, gr)
}

func decodeLines(t *testing.T, r io.Reader) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64*1024), 1024*1024)
	for scan.Scan() {
		var m map[string]any
		require.NoError(t, json.Unmarshal(scan.Bytes(), &m))
		out = append(out, m)
	}
	require.NoError(t, scan.Err())
	return out
}

func TestNewWriterValidatesArgs(t *testing.T) {
	t.Parallel()
	_, err := persistlog.NewWriter("", "cat", "")
	require.Error(t, err)
	_, err = persistlog.NewWriter(t.TempDir(), "", "")
	require.Error(t, err)
}

func TestWriterAppendsAndUsesDatePath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T10:00:00Z")

	w, err := persistlog.NewWriter(root, "sys_events", "", persistlog.WithClock(clock.now))
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	require.NoError(t, w.Append(map[string]any{"op": "start", "n": 1}))
	require.NoError(t, w.Append(map[string]any{"op": "ok", "n": 2}))

	path := filepath.Join(root, "sys_events", "2026-05-10.jsonl")
	lines := readJSONLLines(t, path)
	require.Len(t, lines, 2)
	assert.Equal(t, "start", lines[0]["op"])
	assert.Equal(t, float64(2), lines[1]["n"])
}

func TestWriterSubKeyDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T10:00:00Z")

	subKey := "rengotaku-symphony-issue-366"
	w, err := persistlog.NewWriter(root, "bot_events", subKey,
		persistlog.WithClock(clock.now))
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	require.NoError(t, w.Append(map[string]any{"event": "comment.created"}))

	want := filepath.Join(root, "bot_events", subKey, "2026-05-10.jsonl")
	_, err = os.Stat(want)
	require.NoError(t, err)
}

func TestWriterRotatesOnDateBoundary(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T23:59:00Z")

	w, err := persistlog.NewWriter(root, "sys_events", "",
		persistlog.WithClock(clock.now))
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	require.NoError(t, w.Append(map[string]any{"day": "before"}))

	// Cross UTC midnight.
	clock.advance(2 * time.Minute)
	require.NoError(t, w.Append(map[string]any{"day": "after"}))

	before := readJSONLLines(t, filepath.Join(root, "sys_events", "2026-05-10.jsonl"))
	after := readJSONLLines(t, filepath.Join(root, "sys_events", "2026-05-11.jsonl"))
	require.Len(t, before, 1)
	require.Len(t, after, 1)
	assert.Equal(t, "before", before[0]["day"])
	assert.Equal(t, "after", after[0]["day"])
}

func TestWriterUsesUTCNotLocal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// 2026-05-10 23:30 in UTC+09 == 2026-05-10 14:30 UTC. The file name
	// must use the UTC date.
	jst, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	clock := &fakeClock{t: time.Date(2026, 5, 10, 23, 30, 0, 0, jst)}

	w, err := persistlog.NewWriter(root, "sys_events", "",
		persistlog.WithClock(clock.now))
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	require.NoError(t, w.Append(map[string]any{"x": 1}))

	// 2026-05-10 14:30 UTC → file is 2026-05-10.jsonl. Sanity-check
	// the negative case so a regression that wrote in local zone (which
	// would produce 2026-05-10 anyway here) is still caught — bump JST
	// past midnight so UTC and JST date diverge.
	_, err = os.Stat(filepath.Join(root, "sys_events", "2026-05-10.jsonl"))
	require.NoError(t, err)

	// JST 2026-05-11 02:00 == UTC 2026-05-10 17:00 — same UTC date.
	clock.mu.Lock()
	clock.t = time.Date(2026, 5, 11, 2, 0, 0, 0, jst)
	clock.mu.Unlock()
	require.NoError(t, w.Append(map[string]any{"x": 2}))

	// Still 2026-05-10 in UTC, so no new file.
	_, err = os.Stat(filepath.Join(root, "sys_events", "2026-05-11.jsonl"))
	assert.True(t, errors.Is(err, os.ErrNotExist))
}

func TestWriterConcurrentAppendSafety(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T10:00:00Z")

	w, err := persistlog.NewWriter(root, "sys_events", "",
		persistlog.WithClock(clock.now))
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	const goroutines = 16
	const perGoroutine = 200
	var wg sync.WaitGroup
	var failures atomic.Int32
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				if err := w.Append(map[string]any{"g": gid, "i": i}); err != nil {
					failures.Add(1)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	require.Zero(t, failures.Load())

	path := filepath.Join(root, "sys_events", "2026-05-10.jsonl")
	lines := readJSONLLines(t, path)
	require.Len(t, lines, goroutines*perGoroutine)
	// Spot-check that every (g, i) pair appears exactly once — no
	// torn lines, no duplicate, no loss.
	seen := make(map[[2]int]bool, len(lines))
	for _, m := range lines {
		key := [2]int{int(m["g"].(float64)), int(m["i"].(float64))}
		require.False(t, seen[key], "duplicate record %v", key)
		seen[key] = true
	}
	require.Len(t, seen, goroutines*perGoroutine)
}

func TestWriterCloseIsIdempotent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T10:00:00Z")

	w, err := persistlog.NewWriter(root, "cat", "",
		persistlog.WithClock(clock.now))
	require.NoError(t, err)
	require.NoError(t, w.Append(map[string]any{"x": 1}))
	require.NoError(t, w.Close())
	require.NoError(t, w.Close())
	// After Close, Append must reopen successfully.
	require.NoError(t, w.Append(map[string]any{"x": 2}))
	require.NoError(t, w.Close())

	lines := readJSONLLines(t, filepath.Join(root, "cat", "2026-05-10.jsonl"))
	require.Len(t, lines, 2)
}

// --- Housekeeper --------------------------------------------------

func TestHousekeeperConfigValidation(t *testing.T) {
	t.Parallel()
	_, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{})
	require.Error(t, err)
	_, err = persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir: t.TempDir(), GzipAfterDays: 0, RetentionDays: 90,
	})
	require.Error(t, err)
	_, err = persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir: t.TempDir(), GzipAfterDays: 7, RetentionDays: 7,
	})
	require.Error(t, err)
}

func TestHousekeeperGzipsAndDeletesByDate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T03:00:00Z")

	// Seed files spanning the lifecycle:
	//   today        (no action — too new to gzip)
	//   today-7      (gzip)
	//   today-89     (gzip — still under 90)
	//   today-90     (delete)
	//   today-200    (delete)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-05-10", `{"a":1}`)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-05-03", `{"a":1}`)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-02-10", `{"a":1}`)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-02-09", `{"a":1}`)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2025-10-22", `{"a":1}`)

	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 90,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)

	require.NoError(t, h.Sweep(context.Background()))

	// today: untouched
	assert.FileExists(t, filepath.Join(root, "sys_events", "2026-05-10.jsonl"))
	// today-7: gzip'd
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-05-03.jsonl"))
	assert.FileExists(t, filepath.Join(root, "sys_events", "2026-05-03.jsonl.gz"))
	// today-89: gzip'd
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-02-10.jsonl"))
	assert.FileExists(t, filepath.Join(root, "sys_events", "2026-02-10.jsonl.gz"))
	// today-90: deleted
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-02-09.jsonl"))
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-02-09.jsonl.gz"))
	// today-200: deleted
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2025-10-22.jsonl"))
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2025-10-22.jsonl.gz"))

	// Gzip round-trip preserves the original line.
	got := readGzippedLines(t, filepath.Join(root, "sys_events", "2026-05-03.jsonl.gz"))
	require.Len(t, got, 1)
	assert.Equal(t, float64(1), got[0]["a"])
}

func TestHousekeeperRetentionDisabledKeepsGzipped(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T03:00:00Z")
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2024-01-01", `{"a":1}`)

	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 0,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)
	require.NoError(t, h.Sweep(context.Background()))

	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2024-01-01.jsonl"))
	assert.FileExists(t, filepath.Join(root, "sys_events", "2024-01-01.jsonl.gz"))
}

func TestHousekeeperIsIdempotent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T03:00:00Z")
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-05-03", `{"a":1}`)
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "2026-02-09", `{"a":1}`)

	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 90,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)

	// Two sweeps in a row must yield the same end-state.
	require.NoError(t, h.Sweep(context.Background()))
	require.NoError(t, h.Sweep(context.Background()))
	require.NoError(t, h.Sweep(context.Background()))

	assert.FileExists(t, filepath.Join(root, "sys_events", "2026-05-03.jsonl.gz"))
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-05-03.jsonl"))
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-02-09.jsonl"))
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "2026-02-09.jsonl.gz"))
}

func TestHousekeeperIgnoresForeignFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T03:00:00Z")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sys_events"), 0o700))
	stranger := filepath.Join(root, "sys_events", "README.md")
	require.NoError(t, os.WriteFile(stranger, []byte("hello"), 0o600))
	mustWriteJSONL(t, filepath.Join(root, "sys_events"), "1900-01-01", `{"a":1}`)

	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 90,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)
	require.NoError(t, h.Sweep(context.Background()))

	// Old jsonl was deleted; foreign file is untouched.
	assert.NoFileExists(t, filepath.Join(root, "sys_events", "1900-01-01.jsonl"))
	assert.FileExists(t, stranger)
}

func TestHousekeeperRunStopsOnContextCancel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	clock := newClockAt(t, "2026-05-10T03:00:00Z")
	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 90,
		Interval:      50 * time.Millisecond,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()

	// Give the initial sweep time to run, then cancel.
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestHousekeeperMissingRootIsNoop(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "does-not-exist")
	clock := newClockAt(t, "2026-05-10T03:00:00Z")
	h, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: 7,
		RetentionDays: 90,
	}, persistlog.WithClock(clock.now))
	require.NoError(t, err)
	require.NoError(t, h.Sweep(context.Background()))
}

func mustWriteJSONL(t *testing.T, dir, date, line string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, date+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(line+"\n"), 0o600))
}
