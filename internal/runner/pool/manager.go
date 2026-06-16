package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// ManagerConfig holds the tunables for PoolManager. All durations are
// resolved at construction time so the manager does not need to consult the
// config package at runtime.
type ManagerConfig struct {
	// IdleTimeout is how long a pool may sit without a turn before the idle
	// sweeper destroys it. Mapped from SYMPHONY_POOL_IDLE_TIMEOUT_MIN.
	IdleTimeout time.Duration

	// MaxSize is the hard cap on simultaneously alive pools. When a new
	// GetOrWarm would cross this cap, the LRU (least-recently-active) pool
	// is destroyed first. Mapped from SYMPHONY_POOL_MAX_SIZE.
	MaxSize int

	// DrainTimeout bounds how long destroy waits for in-flight + queued
	// turns. Mapped from SYMPHONY_POOL_DRAIN_TIMEOUT_SEC.
	DrainTimeout time.Duration

	// ShutdownGrace is the SIGTERM → SIGKILL grace window passed to
	// Process.Close. PoC #229 measured ~50ms in practice; the default 10s
	// is a comfortable safety margin that still bounds destroy latency.
	ShutdownGrace time.Duration

	// QueueCap is the per-pool queue buffer. 0 means "block enqueue while a
	// turn is in flight"; a small buffer (default 8) absorbs short bursts
	// of mentions on the same (issue, phase) without backpressuring the
	// dispatcher.
	QueueCap int

	// IdleSweepInterval controls how often the background goroutine scans
	// for idle pools. Should be << IdleTimeout. Default 30s.
	IdleSweepInterval time.Duration

	// MaxProcessAge bounds the wall-clock lifetime of a single pool
	// process. The sweeper destroys any pool whose spawnedAt is older
	// than (now - MaxProcessAge), independently of idle state, so the
	// next Dispatch can spawn a fresh one. 0 disables the cap.
	//
	// The motivating constraint is GH App installation token TTL: the
	// token baked into --setenv GH_TOKEN cannot be refreshed in-place
	// (bwrap freezes the env at exec time), so a long-running pool
	// process eventually sees its `gh`/`git` token expire. With the GH
	// installation token TTL fixed at 1h and `botInstallTokenMinTTL`
	// (#73) demanding ≥10m, 50m is the natural safety margin.
	// Mapped from SYMPHONY_POOL_MAX_PROCESS_AGE_MIN.
	MaxProcessAge time.Duration

	// Metrics is the observability sink for pool lifecycle and dispatch
	// events. Nil is allowed and degrades to NoopMetricsRecorder so unit
	// tests that don't care about metrics stay simple.
	Metrics MetricsRecorder

	// Priming, when non-nil, supplies thread-context priming text the
	// Manager passes to the Spawner on every Spawn (initial + respawn).
	// nil disables priming (identical to pre-#646 behavior).
	//
	// #646: pool process boundaries (max-process-age rotation, mode-switch
	// restart, idle-timeout eviction, crash respawn) drop the prior thread
	// context held only in the dead process's session JSONL. Priming bakes
	// a snapshot of recent thread state into --append-system-prompt at
	// spawn time so the new process can answer "what did you say last
	// time?" without re-fetching on every turn.
	//
	// Errors are logged and swallowed; the Manager continues with an empty
	// priming string rather than blocking dispatch on a transient GitHub
	// API failure.
	Priming PrimingProvider
}

// ErrPoolManagerClosed is returned by Enqueue / GetOrWarm once Close has been
// called. The Manager refuses new work and the caller should treat it as a
// terminal condition for that turn.
var ErrPoolManagerClosed = errors.New("pool manager closed")

// Manager owns the lifecycle of all per-(owner, repo, issue, phase) pool
// processes. It is the public surface of this package — dispatcher code
// (#221, #223 follow-ups) interacts with the pool layer exclusively through
// Manager.
//
// Concurrency model:
//
//   - mu guards the pools map and closed flag. All map mutations take it.
//   - Each pool runs one worker goroutine; that goroutine never touches the
//     Manager's mu.
//   - The idle-sweep goroutine snapshots the pool list under mu, then
//     calls destroy(...) outside mu so a slow destroy does not block
//     concurrent GetOrWarm calls for unrelated keys.
type Manager struct {
	cfg     ManagerConfig
	spawner Spawner

	mu     sync.Mutex
	pools  map[Key]*pool
	closed bool

	// stop signals the idle sweeper to exit. Closed by Close().
	stop     chan struct{}
	stopOnce sync.Once
	// sweeperDone is closed by the sweeper goroutine after it returns,
	// so Close can wait for it.
	sweeperDone chan struct{}
}

// NewManager builds a Manager and starts its background idle-sweep
// goroutine. The caller must call Close to release the goroutine.
func NewManager(cfg ManagerConfig, spawner Spawner) *Manager {
	if cfg.IdleSweepInterval <= 0 {
		cfg.IdleSweepInterval = 30 * time.Second
	}
	if cfg.Metrics == nil {
		cfg.Metrics = NoopMetricsRecorder{}
	}
	m := &Manager{
		cfg:         cfg,
		spawner:     spawner,
		pools:       make(map[Key]*pool),
		stop:        make(chan struct{}),
		sweeperDone: make(chan struct{}),
	}
	go m.runIdleSweeper()
	return m
}

// Enqueue is the dispatcher-facing entrypoint. It lazily warms a pool for
// the given key if one does not yet exist, then publishes a Turn carrying
// the prompt. The returned channel receives exactly one Result; callers
// should select on it together with their own context for cancellation.
//
// The destroy interlock works like this:
//
//   - If the pool is currently in drain (destroy in progress), Enqueue
//     returns ErrPoolManagerClosed-style error so dispatcher can surface
//     a user-visible comment ("the assistant is restarting, please retry").
//   - If the pool was destroyed and removed from the map, the next
//     Enqueue spawns a fresh one (graceful reset path).
func (m *Manager) Enqueue(ctx context.Context, key Key, prompt string) (<-chan Result, error) {
	p, err := m.getOrWarm(ctx, key)
	if err != nil {
		return nil, err
	}
	resultCh := make(chan Result, 1)
	turn := Turn{Prompt: prompt, ResultCh: resultCh}
	if err := p.enqueue(turn); err != nil {
		// Pool was destroyed between getOrWarm and enqueue. Surface to caller
		// so they can decide whether to retry (the next call will spawn a
		// fresh pool).
		return nil, fmt.Errorf("enqueue %s: %w", key, err)
	}
	return resultCh, nil
}

// GetOrWarm is exposed for callers that want to ensure a pool exists
// without immediately enqueuing a turn (e.g. dispatcher pre-warming after
// a status transition — currently unused per "all lazy warm" decision,
// kept for diagnostics + future use).
func (m *Manager) GetOrWarm(ctx context.Context, key Key) error {
	_, err := m.getOrWarm(ctx, key)
	return err
}

func (m *Manager) getOrWarm(ctx context.Context, key Key) (*pool, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrPoolManagerClosed
	}
	if p, ok := m.pools[key]; ok {
		// Health check: if the underlying process is dead, evict and
		// respawn. Alive() is cheap (state read) so doing it under mu is
		// fine.
		if p.proc.Alive() {
			m.mu.Unlock()
			return p, nil
		}
		// Dead. Drop the map entry under mu; destroy() outside.
		delete(m.pools, key)
		m.mu.Unlock()
		_ = p.destroy(ctx, "process died before reuse")
		m.cfg.Metrics.OnPoolDestroyed(key, "process died before reuse")
		m.cfg.Metrics.OnPoolRestart(key, "health_check_failure")
		// fall through to spawn below
		m.mu.Lock()
	}

	// LRU evict if at capacity. Done under mu so two concurrent
	// GetOrWarm calls cannot both bypass the cap.
	if m.cfg.MaxSize > 0 && len(m.pools) >= m.cfg.MaxSize {
		victimKey, victim := m.pickLRULocked()
		if victim != nil {
			delete(m.pools, victimKey)
			m.mu.Unlock()
			slog.Info("pool: LRU evicting to make room",
				"victim", victimKey, "incoming", key)
			_ = victim.destroy(ctx, "lru-evict")
			m.cfg.Metrics.OnPoolDestroyed(victimKey, "lru-evict")
			m.mu.Lock()
		}
	}
	m.mu.Unlock()

	// #646: build priming hints before Spawn. The provider hits the GitHub
	// REST API for issue body + recent comments, which is slow enough that
	// we run it outside mu (same rationale as Spawn itself). Errors are
	// logged-and-swallowed: priming is best-effort, and a transient API
	// failure should never block dispatch — the worst case degrades to
	// pre-#646 behavior (no priming, model re-fetches via gh from inside
	// the sandbox on the first turn).
	hints := m.buildSpawnHints(ctx, key)

	// Spawn outside the lock — Spawner is allowed to do I/O (resolve
	// worktree path, fork bwrap, etc.) which we don't want to serialize
	// across keys.
	proc, err := m.spawner.Spawn(ctx, key, hints)
	if err != nil {
		return nil, fmt.Errorf("spawn %s: %w", key, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// Recheck closed under mu — Close() may have raced with our spawn.
	if m.closed {
		// Best-effort cleanup; we hold no lock on proc beyond this scope.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), m.cfg.DrainTimeout+m.cfg.ShutdownGrace)
			defer cancel()
			proc.Close(ctx, m.cfg.ShutdownGrace)
		}()
		return nil, ErrPoolManagerClosed
	}
	// Recheck map — another goroutine may have spawned the same key while
	// we were spawning. Prefer the existing one to keep behavior
	// deterministic ("first writer wins") and dispose of our duplicate.
	if existing, ok := m.pools[key]; ok && existing.proc.Alive() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), m.cfg.DrainTimeout+m.cfg.ShutdownGrace)
			defer cancel()
			proc.Close(ctx, m.cfg.ShutdownGrace)
		}()
		return existing, nil
	}
	p := newPool(key, proc, m.cfg.QueueCap, m.cfg.DrainTimeout, m.cfg.ShutdownGrace)
	m.pools[key] = p
	slog.Info("pool: warmed", "key", key, "size_after", len(m.pools))
	m.cfg.Metrics.OnPoolWarmed(key)
	return p, nil
}

// buildSpawnHints assembles the SpawnHints the Manager passes to the
// Spawner. Currently #646: priming text from the configured PrimingProvider.
//
// Errors are best-effort — a nil Priming, an empty string, or an error
// from the provider all result in SpawnHints{PrimingPrompt: ""}, which the
// Spawner must treat as "no priming, same as pre-#646 behavior". A
// transient GitHub-API failure here must NEVER block dispatch; the model
// can still re-fetch from inside the sandbox via `gh api`.
func (m *Manager) buildSpawnHints(ctx context.Context, key Key) SpawnHints {
	if m.cfg.Priming == nil {
		return SpawnHints{}
	}
	priming, err := m.cfg.Priming.Priming(ctx, key)
	if err != nil {
		slog.WarnContext(ctx, "pool: priming fetch failed, spawning without priming",
			"key", key, "err", err)
		return SpawnHints{}
	}
	return SpawnHints{PrimingPrompt: priming}
}

// Destroy drops the pool for key (if any) and shuts it down gracefully.
// Idempotent — calling for an unknown key is a no-op.
func (m *Manager) Destroy(ctx context.Context, key Key, reason string) CloseReport {
	m.mu.Lock()
	p, ok := m.pools[key]
	if !ok {
		m.mu.Unlock()
		return CloseReport{}
	}
	delete(m.pools, key)
	m.mu.Unlock()
	report := p.destroy(ctx, reason)
	m.cfg.Metrics.OnPoolDestroyed(key, reason)
	if restart := destroyReasonToRestart(reason); restart != "" {
		m.cfg.Metrics.OnPoolRestart(key, restart)
	}
	return report
}

// destroyReasonToRestart maps internal destroy reasons onto the four
// restart-counter buckets enumerated in #223. Reasons that are pure
// reclamation (idle-timeout, lru-evict, manager-close, issue-close) return
// "" so they don't show up as restarts; the gauge decrement is enough.
func destroyReasonToRestart(reason string) string {
	switch reason {
	case "mode-switch":
		return "mode_switch"
	case "max-process-age":
		return "token_threshold"
	case "process died before reuse", "async-warm-replace":
		return "health_check_failure"
	default:
		return ""
	}
}

// DestroyAllForIssue tears down both the qa and review pools for a given
// issue. Called from the issue-close hook (see #220 design): when an issue
// is closed we drop everything related so no zombie pool keeps an old
// worktree warm.
func (m *Manager) DestroyAllForIssue(ctx context.Context, owner, repo string, issueNumber int, reason string) []CloseReport {
	var victims []*pool
	var victimKeys []Key
	m.mu.Lock()
	for k, p := range m.pools {
		if k.Owner == owner && k.Repo == repo && k.IssueNumber == issueNumber {
			victims = append(victims, p)
			victimKeys = append(victimKeys, k)
		}
	}
	for _, k := range victimKeys {
		delete(m.pools, k)
	}
	m.mu.Unlock()

	reports := make([]CloseReport, 0, len(victims))
	for i, p := range victims {
		slog.Info("pool: destroying for issue close",
			"key", victimKeys[i], "reason", reason)
		reports = append(reports, p.destroy(ctx, reason))
		m.cfg.Metrics.OnPoolDestroyed(victimKeys[i], reason)
		if restart := destroyReasonToRestart(reason); restart != "" {
			m.cfg.Metrics.OnPoolRestart(victimKeys[i], restart)
		}
	}
	return reports
}

// Close stops the idle sweeper and tears down every remaining pool. Safe
// to call multiple times.
func (m *Manager) Close(ctx context.Context) []CloseReport {
	m.stopOnce.Do(func() { close(m.stop) })
	<-m.sweeperDone

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	victims := make([]*pool, 0, len(m.pools))
	keys := make([]Key, 0, len(m.pools))
	for k, p := range m.pools {
		victims = append(victims, p)
		keys = append(keys, k)
	}
	m.pools = map[Key]*pool{}
	m.mu.Unlock()

	reports := make([]CloseReport, 0, len(victims))
	for i, p := range victims {
		slog.Info("pool: closing manager, destroying pool",
			"key", keys[i])
		reports = append(reports, p.destroy(ctx, "manager-close"))
		m.cfg.Metrics.OnPoolDestroyed(keys[i], "manager-close")
	}
	return reports
}

// QASessionIDForIssue returns the session ID of the QA pool process for the
// given issue, or "" if no QA pool is alive. Call this BEFORE DestroyAllForIssue
// so the session ID is captured before the pool is torn down.
func (m *Manager) QASessionIDForIssue(owner, repo string, issueNumber int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := Key{Owner: owner, Repo: repo, IssueNumber: issueNumber, Phase: PhaseQA}
	if p, ok := m.pools[key]; ok {
		return p.proc.SessionID()
	}
	return ""
}

// QAInfoForIssue returns the session ID and worktree path of the QA pool
// process for the given issue atomically, or ("", "") if no QA pool is alive.
// Call this BEFORE DestroyAllForIssue so both values are captured before the
// pool is torn down. The worktree path is needed so SummarizeWithClaude can
// set cmd.Dir correctly for claude --resume.
func (m *Manager) QAInfoForIssue(owner, repo string, issueNumber int) (sessionID, worktreePath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := Key{Owner: owner, Repo: repo, IssueNumber: issueNumber, Phase: PhaseQA}
	if p, ok := m.pools[key]; ok {
		return p.proc.SessionID(), p.proc.WorktreePath()
	}
	return "", ""
}

// Size returns the current pool count. Test helper / observability.
func (m *Manager) Size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pools)
}

// pickLRULocked returns the pool with the oldest lastActiveAt. Caller must
// hold mu. Returns (zero key, nil) when the map is empty.
func (m *Manager) pickLRULocked() (Key, *pool) {
	var victimKey Key
	var victim *pool
	var oldest time.Time
	for k, p := range m.pools {
		la := p.lastActive()
		if victim == nil || la.Before(oldest) {
			victimKey = k
			victim = p
			oldest = la
		}
	}
	return victimKey, victim
}

// runIdleSweeper periodically scans for pools that should be evicted:
//   - idle longer than IdleTimeout (lazy warm gets cheap respawn next time)
//   - spawnedAt older than MaxProcessAge (bound process lifetime so the
//     GH App installation token baked into --setenv GH_TOKEN never goes
//     stale; see ManagerConfig.MaxProcessAge for the 50m rationale).
//
// When both thresholds are <= 0 the loop has nothing to do, but the
// goroutine still parks on m.stop so Close can join cleanly.
func (m *Manager) runIdleSweeper() {
	defer close(m.sweeperDone)
	if m.cfg.IdleTimeout <= 0 && m.cfg.MaxProcessAge <= 0 {
		<-m.stop
		return
	}
	t := time.NewTicker(m.cfg.IdleSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case now := <-t.C:
			m.sweep(now)
		}
	}
}

// sweep snapshots the pool list under mu, picks ones that have been idle
// longer than IdleTimeout OR whose process has been alive longer than
// MaxProcessAge, drops them from the map, then destroys them outside mu so
// a slow destroy does not stall the lock.
func (m *Manager) sweep(now time.Time) {
	idleCutoff := now.Add(-m.cfg.IdleTimeout)
	ageCutoff := now.Add(-m.cfg.MaxProcessAge)
	type victim struct {
		key    Key
		pool   *pool
		reason string
	}
	var victims []victim

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	// Iterate in a deterministic order so test output is stable when
	// multiple pools cross the cutoff in the same tick.
	keys := make([]Key, 0, len(m.pools))
	for k := range m.pools {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, k := range keys {
		p := m.pools[k]
		switch {
		case m.cfg.MaxProcessAge > 0 && p.spawnedAt.Before(ageCutoff):
			victims = append(victims, victim{key: k, pool: p, reason: "max-process-age"})
			delete(m.pools, k)
		case m.cfg.IdleTimeout > 0 && p.lastActive().Before(idleCutoff):
			victims = append(victims, victim{key: k, pool: p, reason: "idle-timeout"})
			delete(m.pools, k)
		}
	}
	m.mu.Unlock()

	if len(victims) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.cfg.DrainTimeout+m.cfg.ShutdownGrace)
	defer cancel()
	for _, v := range victims {
		slog.Info("pool: sweeper destroying",
			"key", v.key, "reason", v.reason,
			"idle_timeout", m.cfg.IdleTimeout, "max_process_age", m.cfg.MaxProcessAge)
		v.pool.destroy(ctx, v.reason)
		m.cfg.Metrics.OnPoolDestroyed(v.key, v.reason)
		if restart := destroyReasonToRestart(v.reason); restart != "" {
			m.cfg.Metrics.OnPoolRestart(v.key, restart)
		}
	}
}
