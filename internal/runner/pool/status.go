package pool

import "errors"

// PoolStatus reports the lifecycle state of the pool entry for a Key. It is
// computed from (a) Process.Alive(), (b) signals raised by the worker when
// SendTurn fails in a way consistent with a dead claude (stdin write
// failed, stdout EOF), and (c) Manager.destroy progress.
//
// The state machine is intentionally tiny — health logic outside this
// package (#221 dispatcher, #235 breaker) cares only about "can I enqueue
// to this pool right now?". The full Alive → Dying → Dead → (gone)
// progression lives inside the pool struct.
type PoolStatus int

const (
	// PoolStatusAbsent means no pool entry exists for the key. The first
	// DispatchWithFallback for the key will lazy-warm one.
	PoolStatusAbsent PoolStatus = iota

	// PoolStatusAlive means the pool's worker is draining its queue and
	// the underlying Process reports Alive() == true. Turns enqueued
	// against an Alive pool follow the pool path.
	PoolStatusAlive

	// PoolStatusDying means a destroy() call is in progress: queue
	// closed, worker draining buffered turns, Process.Close not yet
	// completed. New turns must take the fallback path.
	PoolStatusDying

	// PoolStatusDead means the pool's Process exited (Wait completed,
	// stdout closed, or a SendTurn observed an unrecoverable I/O error)
	// without a graceful destroy. New turns must take the fallback path
	// AND the Manager fires an asynchronous warm so the next mention does
	// not pay the spawn latency.
	PoolStatusDead
)

// String implements fmt.Stringer for log fields.
func (s PoolStatus) String() string {
	switch s {
	case PoolStatusAbsent:
		return "absent"
	case PoolStatusAlive:
		return "alive"
	case PoolStatusDying:
		return "dying"
	case PoolStatusDead:
		return "dead"
	default:
		return "unknown"
	}
}

// ErrFallbackTaken is returned by DispatchWithFallback when the pool was
// not available (Absent / Dying / Dead) and the on-demand fallback was
// invoked. The Result is still returned alongside this error so the
// caller can deliver the reply; the sentinel is purely informational so
// metrics/log layers can distinguish "pool served" from "fallback served"
// without inspecting internal state.
var ErrFallbackTaken = errors.New("pool unavailable, fallback dispatched")

// ErrBreakerOpen is returned when the circuit breaker (#235) refuses the
// fallback (state == OPEN, recovery not elapsed). No Result is produced;
// the dispatcher must surface a user-facing skip ("⚠️ assistant
// temporarily unavailable") on its own.
var ErrBreakerOpen = errors.New("circuit breaker open, fallback skipped")

// ErrProcessDead is the sentinel a Process implementation embeds in
// Result.Err when SendTurn observes the underlying claude has exited
// (stdin write failure, stdout EOF) and the turn cannot be retried on
// this pool. The pool worker uses this to flip itself to PoolStatusDead
// so subsequent DispatchWithFallback calls take the fallback path.
//
// The fake Process used by unit tests synthesises this error directly;
// the real (bwrap+claude long-running) implementation maps the underlying
// io.EOF / *os.PathError into this sentinel.
var ErrProcessDead = errors.New("pool process is dead")
