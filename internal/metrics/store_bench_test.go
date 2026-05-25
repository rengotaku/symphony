package metrics

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkParallelWrites stresses metrics.db with concurrent writes that
// mimic the bot_poller hot paths flagged in #366 / #371:
//
//   - SetLastSeenStatus       — UPSERT on bot_threads (recordNonTasksStatus)
//   - InsertSysEvent          — append-only on sys_events
//   - InsertBotEvent          — append-only on bot_events
//
// For each N in {4, 8, 16, 32}, b.N writes are spread across N goroutines.
// Custom metrics are reported alongside ns/op:
//
//   - busy        : writes that surfaced SQLITE_BUSY to the caller
//   - p50_ms / p95_ms / p99_ms : per-write latency percentiles
//   - writes/sec  : successful writes per wall-second
//
// SQLITE_BUSY is intentionally NOT retried — the goal is to measure what
// the busy_timeout=5000ms PRAGMA absorbs vs. what reaches the caller, so
// before/after comparisons in subsequent persistence-layer changes (jsonl
// migration, split SQLite stores, #366 sub-issues S2..S11) are honest.
//
// Tempdir-backed; never touches the user's metrics.db.
//
// Invoke via:  make bench-persistence
// Or:          go test -run=^$ -bench=BenchmarkParallelWrites -benchtime=5s ./internal/metrics/...
func BenchmarkParallelWrites(b *testing.B) {
	for _, n := range []int{4, 8, 16, 32} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			runParallelWriteBench(b, n)
		})
	}
}

func runParallelWriteBench(b *testing.B, workers int) {
	b.Helper()

	path := filepath.Join(b.TempDir(), "bench.db")
	store, err := Open(path)
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	totalOps := b.N
	if totalOps < workers {
		totalOps = workers
	}

	latencies := make([]time.Duration, totalOps)
	var busyCount int64
	var nextIdx int64

	var wg sync.WaitGroup
	wg.Add(workers)

	b.ResetTimer()
	start := time.Now()
	for w := 0; w < workers; w++ {
		w := w
		go func() {
			defer wg.Done()
			for {
				i := atomic.AddInt64(&nextIdx, 1) - 1
				if i >= int64(totalOps) {
					return
				}
				latency, busy := doBenchWrite(ctx, store, w, i)
				latencies[i] = latency
				if busy {
					atomic.AddInt64(&busyCount, 1)
				}
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	b.StopTimer()

	successCount := int64(totalOps) - busyCount
	p50 := percentile(latencies, 50)
	p95 := percentile(latencies, 95)
	p99 := percentile(latencies, 99)
	wps := 0.0
	if elapsed > 0 {
		wps = float64(successCount) / elapsed.Seconds()
	}

	b.ReportMetric(float64(busyCount), "busy")
	b.ReportMetric(toMillis(p50), "p50_ms")
	b.ReportMetric(toMillis(p95), "p95_ms")
	b.ReportMetric(toMillis(p99), "p99_ms")
	b.ReportMetric(wps, "writes/sec")
}

// doBenchWrite executes one of three write types in round-robin, mimicking
// the bot_poller workload mix. Returns the per-write latency and whether
// SQLITE_BUSY reached the caller.
func doBenchWrite(ctx context.Context, store *Store, worker int, seq int64) (time.Duration, bool) {
	tk := fmt.Sprintf("bench/repo#%d", worker*1_000_000+int(seq))
	t0 := time.Now()
	var err error
	switch seq % 3 {
	case 0:
		_, err = store.StateDB().ExecContext(ctx, `
INSERT INTO bot_threads (thread_key, last_seen_status, created_at, updated_at)
VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(thread_key) DO UPDATE SET
    last_seen_status = excluded.last_seen_status,
    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
			tk, "BENCH_STATUS")
	case 1:
		err = store.InsertSysEvent(ctx, SysEventInsert{
			Op:    "bench.sys_event",
			Phase: "start",
			OpID:  tk,
			Level: "info",
		})
	default:
		err = store.InsertBotEvent(ctx, BotEventInsert{
			ThreadKey: tk,
			Event:     "bench.bot_event",
			Body:      "bench body",
			Actor:     "system",
		})
	}
	return time.Since(t0), isBusyErr(err)
}

// isBusyErr matches SQLITE_BUSY surfaced by modernc.org/sqlite, which is
// returned as a wrapped error whose message contains "database is locked"
// (the canonical SQLite text for code 5).
func isBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "SQLITE_BUSY")
}

func percentile(d []time.Duration, p int) time.Duration {
	if len(d) == 0 {
		return 0
	}
	sorted := make([]time.Duration, len(d))
	copy(sorted, d)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := (len(sorted) - 1) * p / 100
	return sorted[idx]
}

func toMillis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
