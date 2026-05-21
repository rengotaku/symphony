package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// pool wraps one Process plus the bookkeeping PoolManager needs to schedule
// turns on it and decide when to evict it. Each pool runs exactly one worker
// goroutine that drains the queue sequentially — parallel turns against the
// same (issue, phase) are explicitly out of scope (#216 Decision Log #1
// rev. discussion: "同一 (issue, phase) への複数 mention は同じ pool を
// 順次 turn として注入する").
//
// Lifecycle:
//
//	new pool ──spawn ok──▶ worker started ──Enqueue/SendTurn──▶ ... ──Destroy──▶ worker stopped + process closed
//
// pool is internal to this package; callers interact through PoolManager.
type pool struct {
	key   Key
	proc  Process
	queue chan Turn

	// mu guards lastActiveAt and destroyed. The worker goroutine reads
	// destroyed via the channel close signal; everything else takes mu.
	mu           sync.Mutex
	lastActiveAt time.Time
	destroyed    bool

	// spawnedAt is the wall-clock time the underlying Process was
	// handed to newPool. Immutable for the lifetime of the pool, so
	// the sweeper reads it without taking mu.
	spawnedAt time.Time

	// drainTimeout bounds how long Destroy waits for the in-flight turn
	// (if any) to finish before forcing shutdown. Configured via
	// SYMPHONY_POOL_DRAIN_TIMEOUT_SEC (default 30s).
	drainTimeout time.Duration

	// shutdownGrace is the SIGTERM → SIGKILL grace period passed to
	// Process.Close. PoC #229 measured ~50ms for SIGTERM-driven shutdown;
	// the configured value (default ~10s) is a safety margin.
	shutdownGrace time.Duration

	// workerDone is closed by the worker goroutine after it has drained
	// the queue and observed the close signal. Destroy waits on this so
	// no goroutine outlives the pool struct.
	workerDone chan struct{}

	// status is the lifecycle state read by DispatchWithFallback (#221).
	// Atomic so callers can probe it without contending on mu. The
	// worker flips it to PoolStatusDead when SendTurn surfaces
	// ErrProcessDead; destroy flips it to PoolStatusDying. Health probes
	// (Process.Alive()) are not propagated into status — DispatchWithFallback
	// consults Alive() explicitly when status is Alive, since Alive() may
	// change concurrently between the read and the enqueue.
	status atomic.Int32 // PoolStatus
}

// errPoolDestroyed is returned to any Turn caller whose request was enqueued
// before Destroy was called but whose turn had not started executing yet.
var errPoolDestroyed = errors.New("pool destroyed while turn was queued")

// newPool wraps an already-spawned Process. queueCap controls the per-pool
// queue depth — set to 0 to make Enqueue block when a turn is already in
// flight (matches "one turn at a time" semantics with no buffering). A
// modest buffer (8) is fine for short bursts of mentions on the same issue.
func newPool(
	key Key,
	proc Process,
	queueCap int,
	drainTimeout, shutdownGrace time.Duration,
) *pool {
	now := time.Now()
	p := &pool{
		key:           key,
		proc:          proc,
		queue:         make(chan Turn, queueCap),
		lastActiveAt:  now,
		spawnedAt:     now,
		drainTimeout:  drainTimeout,
		shutdownGrace: shutdownGrace,
		workerDone:    make(chan struct{}),
	}
	p.status.Store(int32(PoolStatusAlive))
	go p.runWorker()
	return p
}

// currentStatus returns the lifecycle status atomically.
func (p *pool) currentStatus() PoolStatus {
	return PoolStatus(p.status.Load())
}

// markDead transitions the pool to PoolStatusDead. Idempotent. Called by
// the worker when SendTurn returns a Result.Err wrapping ErrProcessDead,
// or by Manager when it observes Process.Alive() == false.
func (p *pool) markDead() {
	p.status.Store(int32(PoolStatusDead))
}

// enqueue tries to publish a turn onto the queue. Returns an error if the
// pool has been destroyed (the queue is closed at that point). Does not
// block past the queue-cap; caller can rely on Turn.ResultCh for the
// eventual response.
func (p *pool) enqueue(turn Turn) error {
	p.mu.Lock()
	if p.destroyed {
		p.mu.Unlock()
		return fmt.Errorf("%w (key=%s)", errPoolDestroyed, p.key)
	}
	p.mu.Unlock()

	// Defensive recover: if we lost a race with destroy() the channel may
	// already be closed. Treat that as "destroyed during enqueue".
	defer func() {
		_ = recover() //nolint:errcheck // closed-channel send recovers here
	}()
	p.queue <- turn
	return nil
}

// touch updates lastActiveAt to now. Called by the worker after each turn
// completes so the idle-timeout goroutine sees a fresh timestamp.
func (p *pool) touch() {
	p.mu.Lock()
	p.lastActiveAt = time.Now()
	p.mu.Unlock()
}

// lastActive returns lastActiveAt under the mutex. Used by PoolManager's
// idle / LRU eviction loops.
func (p *pool) lastActive() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastActiveAt
}

// runWorker is the per-pool drain loop. It reads turns off the queue
// sequentially, forwards each to the Process, and publishes the Result on
// the turn's ResultCh. When the queue is closed by destroy(), it exits and
// signals via workerDone.
func (p *pool) runWorker() {
	defer close(p.workerDone)
	for turn := range p.queue {
		// Per-turn timeout is not enforced here — the Process implementation
		// owns its own claude-CLI timeout. The pool just makes sure each
		// turn is started in order.
		res := p.proc.SendTurn(context.Background(), turn)
		// #221: any error consistent with claude having exited (stdin
		// write failed, stdout EOF, Wait completed) must flip status to
		// Dead so the next DispatchWithFallback takes the fallback path
		// instead of enqueuing onto a corpse.
		if res.Err != nil && errors.Is(res.Err, ErrProcessDead) {
			p.markDead()
		}
		// Result delivery: ResultCh is cap-1 buffered (see Turn doc), so
		// this never blocks.
		select {
		case turn.ResultCh <- res:
		default:
			// Caller already gave up (e.g. ctx cancelled, channel
			// abandoned). We deliberately don't block.
			slog.Warn("pool: result dropped, caller gone",
				"key", p.key, "err", res.Err)
		}
		close(turn.ResultCh)
		p.touch()
	}
}

// destroy is the graceful shutdown sequence:
//
//  1. mark destroyed (further enqueue calls fail fast)
//  2. close the queue (worker drains remaining buffered turns, then exits)
//  3. wait for in-flight + queued turns to finish, bounded by drainTimeout
//  4. close the underlying Process (SIGTERM → grace → SIGKILL)
//
// Returns the CloseReport from Process.Close so PoolManager can metric/log
// whether SIGKILL fallback was used (see PoC #229: SessionEnd hook does NOT
// fire on SIGKILL).
func (p *pool) destroy(ctx context.Context, reason string) CloseReport {
	p.mu.Lock()
	if p.destroyed {
		p.mu.Unlock()
		return CloseReport{} // idempotent
	}
	p.destroyed = true
	p.mu.Unlock()

	p.status.Store(int32(PoolStatusDying))

	// Reject any new enqueues. Buffered turns continue to drain.
	close(p.queue)

	// Bound the wait for the worker to finish remaining turns.
	select {
	case <-p.workerDone:
	case <-time.After(p.drainTimeout):
		slog.Warn("pool: drain timeout exceeded, forcing close",
			"key", p.key, "drain_timeout", p.drainTimeout, "reason", reason)
	}

	report := p.proc.Close(ctx, p.shutdownGrace)
	if report.ForcedKill {
		slog.Warn("pool: destroy used SIGKILL fallback — SessionEnd hook skipped",
			"key", p.key, "reason", reason, "exit_code", report.ExitCode)
	} else {
		slog.Info("pool: destroyed cleanly",
			"key", p.key, "reason", reason, "exit_code", report.ExitCode)
	}
	return report
}
