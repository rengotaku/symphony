package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// FallbackFunc is the on-demand resume API (#234) the dispatcher hands
// to DispatchWithFallback. It is invoked when the pool path is
// unavailable (Absent / Dying / Dead) and is expected to satisfy the
// turn via `runner.RunBot(opts.ResumeFallback = true)`. The Key gives
// the implementation access to the (issue_number, phase) the prompt
// belongs to so worktree + session resolution can route correctly.
type FallbackFunc func(ctx context.Context, key Key, prompt string) (Result, error)

// DispatchHooks are the optional callbacks DispatchWithFallback fires
// after a fallback turn. The dispatcher uses them to commit mention
// state to bot_mentions (#236) and to thread the breaker (#235) into
// the fallback decision.
type DispatchHooks struct {
	// Breaker, when non-nil, gates fallback attempts via Allow and
	// receives RecordSuccess / RecordFailure on outcomes. nil disables
	// breaker integration so callers that don't care (tests, future
	// non-pool consumers) stay simple.
	Breaker *Breaker

	// OnFallbackSuccess fires exactly once after the fallback turn
	// returned without error. The dispatcher uses it to commit
	// MentionStore.MarkResponded so the #236 dedup gate closes.
	OnFallbackSuccess func()

	// OnFallbackFailure fires exactly once after the fallback turn
	// returned an error (or the pool path returned an unrecoverable
	// error AND the fallback also failed). The dispatcher uses it to
	// commit MentionStore.MarkFailed.
	OnFallbackFailure func()
}

// DispatchSource identifies which path served the turn. Returned alongside
// the Result so callers can log + metric the split without inspecting
// internal state.
type DispatchSource int

const (
	// DispatchSourcePool is "the pool's existing worker handled the
	// turn" — the happy path.
	DispatchSourcePool DispatchSource = iota

	// DispatchSourceFallback is "the on-demand fallback handled the
	// turn" — either the pool was unavailable at dispatch entry, or it
	// died mid-turn. The breaker (if supplied) sees an outcome and the
	// OnFallback* hook fires.
	DispatchSourceFallback
)

// String implements fmt.Stringer for log fields.
func (s DispatchSource) String() string {
	switch s {
	case DispatchSourcePool:
		return "pool"
	case DispatchSourceFallback:
		return "fallback"
	default:
		return "unknown"
	}
}

// DispatchWithFallback is the #221 entrypoint. It runs the prompt for
// key through the long-running pool if one is healthy, otherwise routes
// to the supplied fallback (typically `runner.RunBot` with
// `opts.ResumeFallback = true`). On a fallback dispatch the Manager
// fires an asynchronous warm so the next mention does not pay the spawn
// latency.
//
// Routing decision tree:
//
//	pool status                  → action
//	────────────────────────────── ──────────────────────────────────
//	Absent                       → lazy-warm synchronously, then pool
//	                               path (matches existing Enqueue
//	                               semantics for first-call latency).
//	Alive  + Process.Alive()=ok  → enqueue. If turn returns ErrProcessDead,
//	                               mark Dead and fall through to fallback.
//	Alive  + Process.Alive()=no  → mark Dead, fallback, async-warm.
//	Dying                        → fallback (no async-warm — destroy
//	                               is already remaking the world).
//	Dead                         → fallback, async-warm.
//
// Breaker integration is purely additive: nil Breaker means "always
// admit the fallback". When supplied, OPEN breaker short-circuits with
// ErrBreakerOpen and neither hook fires (the dispatcher must surface a
// user-facing skip message itself, per #235).
func (m *Manager) DispatchWithFallback(
	ctx context.Context,
	key Key,
	prompt string,
	fallback FallbackFunc,
	hooks DispatchHooks,
) (Result, DispatchSource, error) {
	if fallback == nil {
		return Result{}, DispatchSourceFallback, errors.New("DispatchWithFallback: nil fallback")
	}

	// Snapshot the pool entry (if any). Absent = no pool yet for this
	// key; lazy-warm and proceed via the pool path (the spawn cost on
	// the first mention is the same as today). Only Dead / Dying take
	// the fallback path.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Result{}, DispatchSourceFallback, ErrPoolManagerClosed
	}
	p, ok := m.pools[key]
	m.mu.Unlock()

	if !ok {
		// Lazy warm synchronously; if it succeeds, fall through to the
		// pool-path block below. If it fails (Spawner error), fall back
		// so the user still gets a reply.
		warmed, werr := m.getOrWarm(ctx, key)
		if werr != nil {
			slog.Warn("pool: lazy warm failed, falling back",
				"key", key, "err", werr)
			m.cfg.Metrics.OnPoolMiss(key, "cold_start")
			return m.runFallback(ctx, key, prompt, fallback, hooks, false /* asyncWarm: warm already failed */)
		}
		p = warmed
		ok = true
	}

	if ok && p.currentStatus() == PoolStatusAlive && p.proc.Alive() {
		// Try the pool path. If the turn comes back with ErrProcessDead
		// the worker has already flipped status to Dead; we fall through
		// to the fallback below.
		resultCh := make(chan Result, 1)
		turn := Turn{Prompt: prompt, ResultCh: resultCh}
		if err := p.enqueue(turn); err != nil {
			// Pool was destroyed between status read and enqueue. Take
			// the fallback path; no async-warm because the destroyer is
			// presumed to know what it's doing.
			slog.Info("pool: enqueue rejected, falling back",
				"key", key, "err", err)
		} else {
			select {
			case res := <-resultCh:
				if res.Err != nil && errors.Is(res.Err, ErrProcessDead) {
					slog.Warn("pool: process died mid-turn, falling back",
						"key", key, "err", res.Err)
					m.cfg.Metrics.OnPoolMiss(key, "fallback")
					return m.runFallback(ctx, key, prompt, fallback, hooks, true /* asyncWarm */)
				}
				// #280: OAuth access token expired inside the sandbox. Do not
				// surface the raw "Failed to authenticate" text as AssistantText;
				// route to the fallback path so the user gets a proper reply.
				// Mark the pool Dead so scheduleAsyncWarm drops it from the map
				// and respawns a fresh process with refreshed credentials.
				if res.IsAuth401 {
					slog.Warn("pool: claude 401 auth error, routing to fallback",
						"key", key)
					p.markDead()
					m.cfg.Metrics.OnPoolMiss(key, "auth401_fallback")
					return m.runFallback(ctx, key, prompt, fallback, hooks, true /* asyncWarm */)
				}
				if res.Err == nil {
					m.cfg.Metrics.OnPoolHit(key)
				}
				return res, DispatchSourcePool, nil
			case <-ctx.Done():
				return Result{Err: ctx.Err()}, DispatchSourcePool, ctx.Err()
			}
		}
	}

	// Fallback path. Async-warm fires whenever the pool was
	// Absent or Dead so the next mention can use the pool again.
	// Dying skips async-warm — destroy is already in progress and a
	// caller probably scheduled the replacement.
	asyncWarm := !ok || p.currentStatus() != PoolStatusDying
	if ok && !p.proc.Alive() && p.currentStatus() == PoolStatusAlive {
		// Process died but the worker hasn't been woken to observe it.
		// Flip status now so concurrent dispatches see Dead.
		p.markDead()
	}
	m.cfg.Metrics.OnPoolMiss(key, "fallback")
	return m.runFallback(ctx, key, prompt, fallback, hooks, asyncWarm)
}

// runFallback gates the call on the breaker, invokes the supplied
// FallbackFunc, records the outcome, and fires the matching hook.
//
// When asyncWarm is true the Manager also fires off a background
// goroutine to Spawn a fresh Process so the next DispatchWithFallback
// for the same key can use the pool path again. The warm is bounded by
// the Manager's DrainTimeout + ShutdownGrace so a slow spawn does not
// outlive Close().
func (m *Manager) runFallback(
	ctx context.Context,
	key Key,
	prompt string,
	fallback FallbackFunc,
	hooks DispatchHooks,
	asyncWarm bool,
) (Result, DispatchSource, error) {
	if hooks.Breaker != nil && !hooks.Breaker.Allow(key) {
		slog.Warn("pool: breaker OPEN, fallback skipped",
			"key", key, "state", hooks.Breaker.State(key))
		m.cfg.Metrics.OnPoolMiss(key, "circuit_breaker")
		return Result{}, DispatchSourceFallback, fmt.Errorf("%w (key=%s)", ErrBreakerOpen, key)
	}

	if asyncWarm {
		m.scheduleAsyncWarm(key)
	}

	res, err := fallback(ctx, key, prompt)
	if err != nil {
		if hooks.Breaker != nil {
			if _, openedNow := hooks.Breaker.RecordFailure(key); openedNow {
				slog.Warn("pool: fallback failure tripped breaker OPEN",
					"key", key)
				m.cfg.Metrics.OnCircuitBreakerOpened(key)
			}
		}
		if hooks.OnFallbackFailure != nil {
			hooks.OnFallbackFailure()
		}
		return res, DispatchSourceFallback, err
	}

	if hooks.Breaker != nil {
		hooks.Breaker.RecordSuccess(key)
	}
	if hooks.OnFallbackSuccess != nil {
		hooks.OnFallbackSuccess()
	}
	return res, DispatchSourceFallback, nil
}

// scheduleAsyncWarm fires off a background Spawn so the next mention can
// use the pool path. It first drops any existing dead/dying entry from
// the Manager's map so the spawn replaces it cleanly.
//
// Errors are logged-and-swallowed: the user already got their reply via
// the fallback, so failing the warm only costs a future mention another
// fallback turn. We do NOT block the dispatcher on this.
func (m *Manager) scheduleAsyncWarm(key Key) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if existing, ok := m.pools[key]; ok {
		// Drop the dead/dying entry under mu; destroy() is best-effort
		// outside the lock so it doesn't gate the warm.
		if status := existing.currentStatus(); status == PoolStatusDead || status == PoolStatusAbsent {
			delete(m.pools, key)
			m.mu.Unlock()
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), m.cfg.DrainTimeout+m.cfg.ShutdownGrace)
				defer cancel()
				_ = existing.destroy(ctx, "async-warm-replace")
			}()
		} else {
			m.mu.Unlock()
		}
	} else {
		m.mu.Unlock()
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.DrainTimeout+m.cfg.ShutdownGrace)
		defer cancel()
		if _, err := m.getOrWarm(ctx, key); err != nil {
			slog.Warn("pool: async warm failed",
				"key", key, "err", err)
		}
	}()
}
