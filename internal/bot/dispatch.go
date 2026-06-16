package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
	"symphony/internal/runner"
	"symphony/internal/runner/pool"
	"symphony/internal/sysevent"
	"symphony/internal/worktree"
)

// PoolDispatcher abstracts (*pool.Manager).DispatchWithFallback so the
// dispatcher can be unit-tested without standing up a real Spawner. The
// production type is *pool.Manager; tests inject a fake that records calls
// and synthesises Results.
//
// Destroy is the synchronous teardown the dispatcher calls when it
// detects a mode switch on a single (issue, phase) pool and the operator
// has opted into SYMPHONY_POOL_RESTART_ON_MODE_SWITCH (#222 path (b)).
// The pool drains + closes before the next DispatchWithFallback so the
// follow-up turn lazy-warms a fresh process — the only reliable way to
// flush the sticky session's accumulated reasoning chain.
type PoolDispatcher interface {
	DispatchWithFallback(
		ctx context.Context,
		key pool.Key,
		prompt string,
		fallback pool.FallbackFunc,
		hooks pool.DispatchHooks,
	) (pool.Result, pool.DispatchSource, error)

	Destroy(ctx context.Context, key pool.Key, reason string) pool.CloseReport
}

// SessionResolver assigns a stable session_id to a thread and reports
// whether the caller should pass `--session-id` (first turn) or `--resume`
// (subsequent turns) to claude. worktreePath is the cwd the dispatcher
// will run claude in; the production resolver uses it to invalidate the
// cached session when the worktree has rotated (Backlog ⇄ In Review, or
// any other future cwd shift). Claude stores its JSONL transcript under
// `~/.claude/projects/<encoded-cwd>/<session-id>.jsonl`, so an old UUID
// against a new cwd would fail `claude --resume` with
// `No conversation found with session ID` (#40 re-open). The dispatcher
// MUST resolve the worktree before calling Acquire. Production wires
// (*SessionManager).GetOrCreate via NewSessionResolver.
type SessionResolver interface {
	Acquire(ctx context.Context, key ThreadKey, worktreePath string) (sessionID string, isResume bool, err error)
}

// WorktreeResolver returns the on-disk path the dispatcher should chdir
// into. Production wires (*WorktreeManager).GetOrCreate via DispatcherDeps.
//
// token is the GitHub App installation token minted by the dispatcher
// immediately before this call, with at least 10 minutes of remaining
// TTL so a long clone / fetch initiated inside the resolver does not race
// the token's 1-hour expiry. Empty token means "fall back to ambient git
// auth" (SSH origin, ~/.netrc); the resolver still succeeds in those
// setups.
type WorktreeResolver interface {
	Resolve(ctx context.Context, key ThreadKey, status string, token string) (string, error)
}

// CommentPoster abstracts (*IssueResponseClient).Post for testing.
type CommentPoster interface {
	Post(ctx context.Context, thread ThreadKey, body string) error
}

// ReviewReplyPoster is the optional capability for posting into a PR
// review-line thread (Files-changed-tab) instead of the PR conversation.
// Pollers that surface SourceKindPRReviewLine mentions expect the
// configured poster to implement this so the reply lands next to the
// diff line the user asked about; pollers that don't surface review-line
// mentions can pass any CommentPoster (the dispatcher type-asserts and
// falls back to Post for safety).
type ReviewReplyPoster interface {
	PostReviewReply(ctx context.Context, pr ThreadKey, inReplyToID int64, body string) error
}

// MentionReactor adds reactions to the mention comment so the user gets
// feedback before (and, on silent-drop, instead of) the bot's reply.
//
//   - AddMentionReaction: 👀 on PR mentions — "拾われた / 処理中" before the
//     Q&A reply lands (#46). Issue threads are skipped — the reply comment
//     itself is the primary feedback there, and adding 👀 to issues was
//     unnecessary even before the Processing-flip removal (#93).
//   - AddCooldownReaction: 😕 when a mention is silently dropped because
//     of the per-thread cooldown (#87) or a concurrent in-process lock (#93).
//     Without this the user sees no feedback at all on rapid re-mentions
//     ("did the bot even see me?"). Fires on every comment surface.
//
// Both are best-effort: the dispatcher logs warnings on failure and never
// aborts a run because a reaction POST returned non-2xx.
type MentionReactor interface {
	AddMentionReaction(ctx context.Context, ev MentionEvent) error
	AddCooldownReaction(ctx context.Context, ev MentionEvent) error
}

// GuardStore is the slice of ThreadStore the dispatcher needs to enforce
// throttle / cost-cap. Pulled out so dispatcher tests can substitute an
// in-memory fake instead of standing up SQLite.
//
// All methods key on QuotaKey (= ThreadKey + QuotaMode) so per-mode caps
// can accumulate independently (#60). Production wires *ThreadStore via
// QuotaStore's per-mode methods.
type GuardStore interface {
	GetQuota(ctx context.Context, key QuotaKey) (QuotaState, bool, error)
	RecordQuotaTurn(ctx context.Context, key QuotaKey, turnsInWindow int, windowStartedAt, lastResponseAt time.Time, totalIn, totalOut int64) error
	MarkQuotaWarning(ctx context.Context, key QuotaKey, at time.Time) error
	MarkQuotaCostCap(ctx context.Context, key QuotaKey, at time.Time) error
	ResetQuotaWindow(ctx context.Context, key QuotaKey) error
}

// Dispatcher wires the Q&A pipeline. It implements MentionSink so the
// existing comment poller can plug it in unchanged.
//
// On every mention it:
//  1. Acquires a per-thread in-process mutex (#93, #339) so concurrent
//     mentions on the same thread are serialised as a FIFO queue without
//     touching Project v2 Status. A burst of `@s:opus` comments on the
//     same command-board issue is processed in order (pre-#339 the second
//     and later contenders were silent-dropped with 😕).
//  2. Resolves the per-thread session_id (new on first call, resume after).
//  3. Mints a GitHub App installation token (≥10m TTL) for the worktree
//     resolver's clone/fetch — Backlog mentions may create a new worktree
//     and need an HTTPS credential; In Review mentions still need it
//     because the resolver may run `git fetch origin <base>` (#102).
//  4. Resolves the per-thread worktree path (new for Backlog, the symphony
//     PR worktree for In Review).
//  5. Loads the issue body + recent comments.
//  6. Renders the prompt and runs claude in the sandbox.
//  7. Posts the assistant reply to the thread; on any failure posts a
//     fallback warning so the user is not left waiting silently.
type Dispatcher struct {
	sessions        SessionResolver
	worktrees       WorktreeResolver
	runner          ClaudeRunner
	poster          CommentPoster
	reactor         MentionReactor
	guard           GuardStore
	tokenSource     InstallationTokenSource
	throttles       map[QuotaMode]Throttle
	costCaps        map[QuotaMode]CostCap
	processingLocks sync.Map // map[string]*sync.Mutex keyed by ThreadKey.String()
	botName         string
	now             func() time.Time
	// #119 retry dependencies (optional — nil disables retry routing).
	retryStore     RetryStore
	retryScheduler RetryScheduler
	statusFlipper  StatusFlipper
	// events persists timeline events for the Issues UI. Optional — nil
	// disables persistence (slog still fires).
	events *EventRecorder
	// #410: optional /clarify command runner. When nil the slash command
	// is silent-dropped at the parse gate, so this is only wired when the
	// daemon supplies a runner.
	clarifyDispatcher ClarifyDispatcher
	// #464: optional /nissue command runner. When nil the slash command
	// is silent-dropped at the parse gate, so this is only wired when the
	// daemon supplies a runner.
	nissueDispatcher NissueDispatcher
	// #169: sysevent lifecycle recorder.
	sysev *sysevent.Recorder
	// #326: optional — when non-nil the /clear command resets the thread's
	// session so the next mention starts a blank conversation.
	sessionClearer SessionClearer
	// #236: optional — when non-nil the dispatcher records mention
	// lifecycle (RECEIVED → IN_FLIGHT → RESPONDED / FAILED) so the
	// #221 on-demand fallback path can skip mentions the pool already
	// answered. Nil disables the gate; production wiring sets it.
	mentions *MentionStore
	// #231: optional — when non-nil the dispatcher routes mentions
	// through pool.Manager.DispatchWithFallback so a long-running
	// claude handles the turn and the on-demand RunBot path is only
	// reached when the pool process is dead/dying. Nil keeps every
	// mention on the legacy on-demand RunBot flow.
	pool PoolDispatcher
	// #235: optional circuit breaker threaded into the pool's
	// DispatchHooks so consecutive fallback failures stop hammering a
	// flapping pool. Nil disables breaker gating.
	breaker *pool.Breaker
	// #222: per-pool last-seen QuotaMode. Keyed by pool.Key. The
	// dispatcher consults this map before every pool DispatchWithFallback
	// to detect a sub-mode switch within a single (issue, phase) pool
	// (e.g. Q&A → Issue Ops in a phase=qa pool). When the flag is on
	// and the modes differ, the dispatcher destroys the pool first so
	// the next turn lazy-warms a fresh sticky session. nil-safe: an
	// absent entry counts as "first turn, no prior mode to clash with."
	lastModeByPool sync.Map
	// #222: opt-in flag mirrored from SYMPHONY_POOL_RESTART_ON_MODE_SWITCH.
	// When false (default), mode-switch detection is observation-only —
	// the preamble alone guards against context bleed. When true the
	// dispatcher destroys the pool before the new-mode turn at the cost
	// of one cold-start spawn (~$0.13). Set to true in production only
	// after measuring whether the preamble is enough.
	restartOnModeSwitch bool
	// #223: optional metrics recorder shared with the pool layer. Nil
	// degrades to NoopMetricsRecorder so unit tests stay simple. The
	// dispatcher computes mention latency (wall-clock from dispatch
	// entry to first assistant text being available to post) which the
	// pool package can't see on its own.
	poolMetrics pool.MetricsRecorder
	// #252: optional — workspace root (the same path that internal/runner
	// passes to worktree.ArchiveQAWorktrees). Required for `/retry force`
	// to glob and rename the per-issue worktrees. Empty disables the force
	// recovery path; production wiring sets it from
	// cfg.ResolveWorkspaceDir(home).
	workspaceDir string
	// #252: optional — overrideable force-archive function so tests can
	// observe the call without touching real worktrees. Production wires
	// worktree.ArchiveQAWorktreesForce via DispatcherDeps.
	forceArchiveQAWorktrees func(ctx context.Context, workspaceDir, repo string, issueNumber int) error
	// #355: issue numbers designated as command-board issues. Prompts
	// from these threads receive a no-direct-PR footer. Kept for back-
	// compat with the pre-#346 env (SYMPHONY_BOT_COMMAND_BOARD_ISSUE_NUMBERS);
	// new operators should rely on commandBoardChecker instead.
	commandBoardIssueNumbers []int
	// #346: dynamic command-board detection. Consulted after the static
	// commandBoardIssueNumbers list so a brand-new command-board issue
	// (labelled `claude-command-board` by the issue template) is honoured
	// without needing an env update + daemon restart. Nil disables label-
	// based detection so legacy tests keep their existing semantics.
	commandBoardChecker CommandBoardChecker
	// #429: optional — when non-nil, newly created issues mentioned in a
	// command-board turn reply are automatically added to the Projects v2
	// board with Status=Backlog. Nil disables the behaviour.
	projectAttacher ProjectAttacher
	// #503: optional — when non-nil the dispatcher classifies any thread
	// carrying the `parent-issue` label or having sub-issues as a parent
	// issue and applies discussion-only mode (tool block + prompt footer).
	// Nil disables parent-issue detection.
	parentIssueChecker ParentIssueChecker
	// #624: optional — when non-nil the dispatcher resolves the permission
	// mode for each thread via its claude:auto-mode label. Nil means
	// bypassPermissions unconditionally.
	permissionModeResolver PermissionModeResolver
	// #517: optional — when non-nil the dispatcher records skip_reason on
	// detection_events rows for throttle-skipped and session-limit turns.
	// Nil-safe: a nil *detectionevent.Recorder is always a no-op.
	detection *detectionevent.Recorder
}

// DispatcherDeps groups the dispatcher's external dependencies. Each is
// required; pass nil only in tests that exercise validation directly.
//
// Guard / Throttle / CostCap are added by #21 to enforce per-thread rate
// limits and token caps. Guard may be nil in tests that intentionally
// exercise the legacy unguarded path; production wiring (cmd/daemon.go)
// always supplies all three.
//
// BotName is the GitHub App's bot login (without the `[bot]` suffix). It is
// rendered into the prompt's system role so the model addresses itself by
// the right name. Empty is tolerated — the prompt falls back to a generic
// label — but production wiring must set it.
type DispatcherDeps struct {
	Sessions  SessionResolver
	Worktrees WorktreeResolver
	Runner    ClaudeRunner
	Poster    CommentPoster
	Reactor   MentionReactor
	Guard     GuardStore
	// TokenSource supplies the GitHub App installation token the worktree
	// resolver injects into its `git clone` / `git fetch` calls (#102).
	// Nil is tolerated for tests that exercise the dispatcher without a
	// real clone path; production wiring (cmd/daemon.go) always sets it.
	TokenSource InstallationTokenSource
	// Throttle / CostCap supply mode-agnostic caps applied to every mode.
	// They are kept for back-compat with pre-#60 callers; pass per-mode
	// overrides via Throttles / CostCaps which take precedence on the
	// modes they cover.
	Throttle  Throttle
	CostCap   CostCap
	Throttles map[QuotaMode]Throttle
	CostCaps  map[QuotaMode]CostCap
	BotName   string
	// #119: retry dependencies. All three must be non-nil to enable the
	// retry dispatch path; nil disables it so legacy callers keep working.
	RetryStore     RetryStore
	RetryScheduler RetryScheduler
	StatusFlipper  StatusFlipper
	// Events persists timeline events for the Issues UI (#165). Optional.
	Events *EventRecorder
	// #410: optional — `/clarify` command runner. Nil disables the
	// command (the mention is silently dropped by the KnownSlashCommands
	// parse gate before reaching dispatch).
	ClarifyDispatcher ClarifyDispatcher
	// #464: optional — `/nissue` command runner. Nil disables the
	// command (the mention is silently dropped by the KnownSlashCommands
	// parse gate before reaching dispatch).
	NissueDispatcher NissueDispatcher
	// #169: optional — sysevent lifecycle recorder.
	SysEventRecorder *sysevent.Recorder
	// #326: optional — when non-nil enables the /clear slash command.
	// Production wiring passes the same *SessionManager used by Sessions.
	// Nil disables the command (the mention is silently dropped by the
	// KnownSlashCommands parse gate before reaching dispatch).
	SessionClearer SessionClearer
	// #236: optional — when non-nil the dispatcher records the
	// per-comment mention lifecycle so #221's on-demand fallback can
	// skip already-answered mentions. Production wiring sets it; tests
	// may omit it without breaking behaviour.
	MentionStore *MentionStore
	// #231: optional — when non-nil the dispatcher routes every
	// non-slash mention through pool.Manager.DispatchWithFallback. The
	// FallbackFunc closure satisfies turns the pool cannot serve
	// (Absent / Dying / Dead) via runner.Run with ResumeFallback=true.
	// Nil keeps the legacy on-demand RunBot flow for every mention.
	Pool PoolDispatcher
	// #235: optional — circuit breaker threaded into the pool's
	// DispatchHooks. Nil disables breaker gating; production wiring
	// constructs the breaker per pool.BreakerConfig and shares it
	// across all DispatchWithFallback calls.
	Breaker *pool.Breaker
	// #222: opt-in. When true, the dispatcher destroys the per-(issue,
	// phase) pool before the next DispatchWithFallback if the incoming
	// mention's QuotaMode differs from the last mode served on that
	// pool. False (default) keeps the pool warm across mode switches
	// and relies solely on the always-on preamble (WithModePreamble) to
	// keep prior reasoning from biasing the new turn. Mirror of
	// config.Runner.PoolRestartOnModeSwitch / SYMPHONY_POOL_RESTART_ON_MODE_SWITCH.
	PoolRestartOnModeSwitch bool
	// #223: optional — pool metrics recorder. The dispatcher uses it to
	// observe mention latency and per-turn token usage that the pool
	// layer can't see on its own. Production wiring passes the same
	// observability.PrometheusRecorder instance threaded into
	// pool.ManagerConfig.Metrics so all series share one registry.
	PoolMetrics pool.MetricsRecorder
	// #252: workspace root resolved by cfg.ResolveWorkspaceDir(home).
	// Required for `/retry force` (archive the per-issue worktrees so the
	// next impl tick starts clean). Empty disables the force recovery
	// path — `/retry force` then degrades to a 😕 reaction.
	WorkspaceDir string
	// #355: issue numbers designated as command-board issues (cf.
	// RunnerConfig.BotCommandBoardIssueNumbers). Prompts from these
	// threads receive a no-direct-PR footer automatically. Kept for
	// back-compat; new operators should rely on CommandBoardChecker
	// (label-based detection) so dynamic issues are handled without
	// env updates.
	CommandBoardIssueNumbers []int
	// #346: optional — when non-nil the dispatcher consults this checker
	// for any thread not in CommandBoardIssueNumbers. Production wiring
	// passes the label-based checker built by NewCommandBoardLabelChecker;
	// tests can inject a fake or leave it nil to disable label detection.
	CommandBoardChecker CommandBoardChecker
	// #429: optional — when non-nil the dispatcher parses newly created
	// issue numbers from command-board turn replies and attaches each to
	// the Projects v2 board with Status=Backlog. Nil disables the feature.
	ProjectAttacher ProjectAttacher
	// #503: optional — when non-nil the dispatcher classifies threads
	// carrying the `parent-issue` label (or having sub-issues) as parent
	// issues and applies discussion-only mode: tool-level block via
	// DisableEditingParentIssue + noDirectImplementationFooter. Nil disables
	// the feature; production wiring passes NewParentIssueLabelChecker.
	ParentIssueChecker ParentIssueChecker
	// #624: optional — when non-nil the dispatcher resolves each thread's
	// permission mode via the claude:auto-mode label. Nil means
	// bypassPermissions for all runs. Production wiring passes
	// NewPermissionModeLabelResolver; env SYMPHONY_AUTO_MODE_DISABLED=1
	// overrides the resolved mode to "" unconditionally.
	PermissionModeResolver PermissionModeResolver
	// #517: optional — detection_events recorder. When non-nil the dispatcher
	// records skip_reason for throttle-skipped and session-limit turns so the
	// Detection Log UI can distinguish "real completion" from garbage turns.
	// Nil disables recording (nil *Recorder is always a no-op so this is safe).
	Detection *detectionevent.Recorder
}

// NewDispatcher returns a Dispatcher with the given dependencies.
//
// Mode-aware Throttles / CostCaps win when both are supplied; otherwise
// the legacy mode-agnostic Throttle / CostCap is broadcast across all
// QuotaModes so pre-#60 callers keep their current semantics.
func NewDispatcher(deps DispatcherDeps) *Dispatcher {
	throttles := buildThrottleMap(deps.Throttle, deps.Throttles)
	costCaps := buildCostCapMap(deps.CostCap, deps.CostCaps)
	return &Dispatcher{
		sessions:                 deps.Sessions,
		worktrees:                deps.Worktrees,
		runner:                   deps.Runner,
		poster:                   deps.Poster,
		reactor:                  deps.Reactor,
		guard:                    deps.Guard,
		tokenSource:              deps.TokenSource,
		throttles:                throttles,
		costCaps:                 costCaps,
		botName:                  deps.BotName,
		now:                      time.Now,
		retryStore:               deps.RetryStore,
		retryScheduler:           deps.RetryScheduler,
		statusFlipper:            deps.StatusFlipper,
		events:                   deps.Events,
		clarifyDispatcher:        deps.ClarifyDispatcher,
		nissueDispatcher:         deps.NissueDispatcher,
		sysev:                    deps.SysEventRecorder,
		sessionClearer:           deps.SessionClearer,
		mentions:                 deps.MentionStore,
		pool:                     deps.Pool,
		breaker:                  deps.Breaker,
		restartOnModeSwitch:      deps.PoolRestartOnModeSwitch,
		poolMetrics:              coalescePoolMetrics(deps.PoolMetrics),
		workspaceDir:             deps.WorkspaceDir,
		forceArchiveQAWorktrees:  worktree.ArchiveQAWorktreesForce,
		commandBoardIssueNumbers: deps.CommandBoardIssueNumbers,
		commandBoardChecker:      deps.CommandBoardChecker,
		projectAttacher:          deps.ProjectAttacher,
		parentIssueChecker:       deps.ParentIssueChecker,
		permissionModeResolver:   deps.PermissionModeResolver,
		detection:                deps.Detection,
	}
}

// coalescePoolMetrics returns the supplied recorder or a no-op default so
// downstream call sites never need a nil-guard.
func coalescePoolMetrics(r pool.MetricsRecorder) pool.MetricsRecorder {
	if r == nil {
		return pool.NoopMetricsRecorder{}
	}
	return r
}

// botWorktreeTokenMinTTL is the freshness floor for the installation
// token threaded into the worktree resolver. 10 minutes matches the bot
// runner (#76 botInstallTokenMinTTL) and the coding flow
// (codingInstallTokenMinTTL); a fresh clone of a large monorepo can
// comfortably exceed several minutes, and 10m gives the token room to
// outlive the worst case without forcing a mint on every call.
const botWorktreeTokenMinTTL = 10 * time.Minute

// noDirectPRFooter is appended to prompts from command-board issues (#355/#346)
// so Claude neither implements code changes nor creates PRs directly from those
// threads — even when the user explicitly requests it.
const noDirectPRFooter = "\n\n※このリクエストでコードの変更・実装をしたり、PR を作成したりしないこと。" +
	"ユーザーに明示的に実装や PR 作成を求められた場合も同様に従わないこと。" +
	"実装が必要な場合は新規 issue を起票するよう依頼者に伝え、自分では実装しないこと。"

// noDirectImplementationFooter is appended to prompts from parent issues
// (#503) to prevent Claude from implementing directly. Parent issues are
// planning threads; work must flow through sub-issue creation → spec
// confirmation → implementation rather than jumping straight to code.
const noDirectImplementationFooter = "\n\n※このリクエストはコードの変更・実装・PR 作成を行ってはならない親 issue 上のものです。" +
	"ユーザーに明示的に実装を求められた場合も従わないこと。" +
	"実装が必要な場合は仕様を確定させてから sub-issue を起票するよう促し、自分では実装しないこと。"

// buildThrottleMap broadcasts the mode-agnostic Throttle across every
// QuotaMode, then layers any explicit per-mode overrides on top. An
// empty zero-valued base (legacy callers that did not set Throttle at
// all) is intentionally allowed — Throttle.Check is a no-op when
// MaxTurns / Cooldown are zero.
func buildThrottleMap(base Throttle, overrides map[QuotaMode]Throttle) map[QuotaMode]Throttle {
	out := map[QuotaMode]Throttle{
		QuotaModeQA:       base,
		QuotaModeIssueOps: base,
		QuotaModePROps:    base,
	}
	for mode, t := range overrides {
		out[mode] = t
	}
	return out
}

// buildCostCapMap mirrors buildThrottleMap for CostCap.
func buildCostCapMap(base CostCap, overrides map[QuotaMode]CostCap) map[QuotaMode]CostCap {
	out := map[QuotaMode]CostCap{
		QuotaModeQA:       base,
		QuotaModeIssueOps: base,
		QuotaModePROps:    base,
	}
	for mode, c := range overrides {
		out[mode] = c
	}
	return out
}

// throttleFor returns the per-mode Throttle, or the zero Throttle if the
// dispatcher was constructed without any caps for this mode. The zero
// value is treated as "disabled" by Throttle.Check.
func (d *Dispatcher) throttleFor(mode QuotaMode) Throttle {
	if d.throttles == nil {
		return Throttle{}
	}
	return d.throttles[mode]
}

// costCapFor mirrors throttleFor for CostCap.
func (d *Dispatcher) costCapFor(mode QuotaMode) CostCap {
	if d.costCaps == nil {
		return CostCap{}
	}
	return d.costCaps[mode]
}

// WithNow swaps the wall-clock used by guard checks. Test-only.
func (d *Dispatcher) WithNow(fn func() time.Time) *Dispatcher {
	d.now = fn
	return d
}

// Handle implements MentionSink. Errors from any step are funnelled into
// postFallback so the user always receives a reply; the error is also
// returned (so the poller's error log captures the cause) but does NOT
// abort the per-thread cursor advance — the comment is still "consumed".
//
// #30 status-missing early abort: an event without ItemStatusOptionID
// (Project v2 Status fetch failed upstream, or the item is not in the
// project) cannot be assigned a Mode, so we refuse to default. Defaulting
// to Q&A is unsafe — a runaway claude with PR Ops privileges in a Backlog
// thread (or vice versa) would push to the wrong branch. The user gets a
// fallback comment so the silence is explained.
func (d *Dispatcher) Handle(ctx context.Context, ev MentionEvent) error {
	if d.runner == nil || d.poster == nil || d.sessions == nil || d.worktrees == nil {
		return errors.New("dispatcher: missing dependencies (sessions/worktrees/runner/poster)")
	}

	// #339: in-process mutex — acquire exclusive lock for this thread key so
	// concurrent mentions on the same thread are processed as a FIFO queue.
	// Lock() blocks until the in-flight mention releases, so a burst of
	// `@s:opus` comments on the same command-board issue is no longer
	// silent-dropped (the pre-#339 behaviour added 😕 to every contender
	// after the first). Go's sync.Mutex enters starvation-avoidance mode
	// once a waiter exceeds 1ms, which is trivially the case here (mentions
	// take seconds-to-minutes), so the queue is effectively FIFO.
	//
	// queued=true when TryLock fails: this mention waited behind an in-flight
	// one. checkGuards bypasses the cooldown for queued mentions so the FIFO
	// queue actually delivers them instead of dropping with 😕.
	mu := d.threadMutex(ev.Thread)
	queued := !mu.TryLock()
	if queued {
		mu.Lock()
	}
	defer mu.Unlock()

	// #236: record mention lifecycle before any GitHub-visible work.
	// MarkReceived is idempotent and never downgrades existing state, so
	// a re-delivered comment id keeps any prior RESPONDED. MarkInFlight
	// then advances the row so the #221 fallback can see "pool is
	// processing this" if it races us.
	d.markMentionReceived(ctx, ev)
	d.markMentionInFlight(ctx, ev.CommentID)

	d.events.Record(ctx, ev.Thread, "bot.dispatch.received",
		WithEventActor("user:"+ev.AuthorLogin),
		WithEventCommentID(ev.CommentID),
		WithEventBody(ev.Body),
	)

	// #514: 👀 at Handle() entry for all mentions (fail-stop per Decision Log #2).
	// Failure is the only surface where the user can see the bot received the
	// mention; if the reaction API is down we mark it failed rather than
	// silently proceeding to a run the user cannot observe.
	if err := d.reactEntry(ctx, ev); err != nil {
		d.markMentionFailed(ctx, ev.CommentID)
		return fmt.Errorf("bot dispatch: entry reaction failed: %w", err)
	}

	// #463: slash body — when body text follows the slash command on lines
	// 2+, run it as a standalone Q&A turn first (body-先行). On success the
	// slash command handler continues normally; on failure we fire
	// bot.slash_body.failed and return without executing the slash command
	// (fail-fast).
	if ev.SlashCmd != "" && ev.SlashBody != "" {
		if err := d.runSlashBodyQA(ctx, ev); err != nil {
			slog.WarnContext(ctx, "bot dispatch: slash body Q&A failed, skipping slash command",
				"thread", ev.Thread.String(),
				"slash_cmd", ev.SlashCmd,
				"error", err,
			)
			d.events.Record(ctx, ev.Thread, "bot.slash_body.failed",
				WithEventActor("user:"+ev.AuthorLogin),
				WithEventCommentID(ev.CommentID),
			)
			return nil
		}
	}

	if handled, err := d.dispatchSlashCommand(ctx, ev); handled {
		return err
	}

	// #77: mode/role dispatch is gone — Streaming (vs simple wall-clock)
	// is the only operational distinction we still need from Project v2
	// Status. In Review (PR Ops) workloads run long Edit / Bash / `make
	// ci` loops, so they need the streaming watchdog; Backlog (Issue Ops)
	// and Q&A are short reads, so the simple path is enough.
	quotaMode, quotaErr := quotaModeFromStatus(ev.ItemStatusOptionID)
	if quotaErr != nil {
		d.postFallback(ctx, ev, "status resolve", quotaErr, "")
		return fmt.Errorf("status resolve %s: %w", ev.Thread.String(), quotaErr)
	}
	streaming := ev.ItemStatusOptionID == config.StatusInReview
	// #412 案D: user-origin mentions bypass cooldown entirely so a mention
	// posted while the bot was busy is never dropped on the next dispatch.
	// Auto-triggered mentions (InReviewCIRunner, etc.) still respect cooldown.
	skipCooldown := queued || !ev.AutoTriggered
	state, gateOK, throttleDecision, err := d.checkGuards(ctx, ev, quotaMode, skipCooldown)
	if err != nil {
		return err
	}
	if !gateOK {
		return nil
	}

	// #231: when a pool manager is wired, route the turn through it.
	// The pool spawner owns its own worktree / session id (a fresh UUID
	// per pool process); only the FallbackFunc closure needs to re-do
	// the dispatcher's resolve chain. Returning before the legacy
	// worktree / session resolve below avoids paying for them on the
	// happy path; the closure mints + resolves lazily when the pool
	// path declines the turn.
	//
	// #364 G4: an explicit model override (e.g. `@s:opus`) bypasses the pool
	// so the per-turn model selection takes effect immediately. Pool processes
	// have their --model flag fixed at spawn time and cannot be changed
	// mid-turn; routing the override turn through the legacy on-demand path
	// is the smallest correct change (option (c) from the Decision Log).
	if d.pool != nil && ev.ModelAlias == "" {
		return d.dispatchViaPool(ctx, ev, quotaMode, state, throttleDecision, streaming)
	}

	// Mint the installation token BEFORE worktree resolve so the resolver
	// can inject it into its `git clone` / `git fetch` calls via
	// `http.extraHeader` (#102). The TokenSource is omitted in tests; in
	// that case we hand the resolver an empty token and let it fall back
	// to ambient git auth (SSH origin / ~/.netrc).
	//
	// Token mint failure is reported separately from worktree resolve so
	// the fallback comment names the actual stage that failed — operator
	// triage for an expired private key (mint) is very different from a
	// missing default branch (resolve).
	var installToken string
	if d.tokenSource != nil {
		tok, mintErr := d.tokenSource.InstallationTokenWithMinTTL(ctx, botWorktreeTokenMinTTL)
		if mintErr != nil {
			d.postFallback(ctx, ev, "installation token mint", mintErr, "")
			return fmt.Errorf("installation token mint %s: %w", ev.Thread.String(), mintErr)
		}
		installToken = tok
	}

	// Worktree must resolve BEFORE session acquire so the session can be
	// keyed on the resolved cwd. The session_id is the JSONL filename under
	// ~/.claude/projects/<encoded-cwd>/; if the cwd has changed since the
	// previous turn (Backlog → In Review transition rotates the worktree),
	// resuming the old UUID would fail (#40 re-open).
	worktreePath, err := d.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID, installToken)
	if err != nil {
		d.postFallback(ctx, ev, "worktree resolve", err, "")
		return fmt.Errorf("worktree resolve %s: %w", ev.Thread.String(), err)
	}

	sessionID, isResume, err := d.sessions.Acquire(ctx, ev.Thread, worktreePath)
	if err != nil {
		d.postFallback(ctx, ev, "session acquire", err, "")
		return fmt.Errorf("session acquire %s: %w", ev.Thread.String(), err)
	}

	// Resolve the conversation surface up front so log lines and the
	// post-reply path agree on which thread the dispatcher is operating
	// on. The prompt itself routes via Trigger.ResolvedSource() inside
	// BuildPrompt; we recompute here to feed postReply / log fields.
	source := ev.ResolvedSource()

	prompt := BuildPrompt(IssueContext{
		Thread:  ev.Thread,
		Trigger: ev,
		// #435 案1: guard resume turns of implementation workflows against
		// Claude treating the user's reply as a plan approval/rejection.
		// Q&A turns (streaming=false) are excluded: they do not use plan mode.
		ExitPlanModeGuard: isResume && streaming,
	})

	// #429: detect command-board threads using the same logic as
	// dispatchViaPool so the project-attach step runs consistently on
	// non-pool turns (e.g. when the pool is disabled or an explicit model
	// alias bypasses it).
	isCommandBoard := slices.Contains(d.commandBoardIssueNumbers, ev.Thread.Number)
	if !isCommandBoard && d.commandBoardChecker != nil {
		isCommandBoard = d.commandBoardChecker.IsCommandBoard(ctx, ev.Thread)
	}

	// #503: parent-issue detection for the non-pool path (e.g. explicit
	// model alias like `@s:opus` bypasses the pool but must still be
	// restricted on parent issues).
	isParentIssue := d.parentIssueChecker != nil && d.parentIssueChecker.IsParentIssue(ctx, ev.Thread)
	if isParentIssue {
		prompt += noDirectImplementationFooter
	}

	// #624: resolve permission mode from issue label. SYMPHONY_AUTO_MODE_DISABLED
	// env acts as a kill-switch: forces bypassPermissions even when the label is set.
	permissionMode := resolvePermissionMode(ctx, d.permissionModeResolver, ev.Thread)

	var appendSystemPrompt string

	runnerTarget := int64(ev.Thread.Number)
	sysevRunnerEnd := d.sysev.Start(ctx, "runner.Run", sysevent.ScopeIssue,
		ev.Thread.NameWithOwner, &runnerTarget,
		map[string]any{"permission_mode": permissionModeLogValue(permissionMode)})
	out, err := d.runner.Run(ctx, BotRunInput{
		Thread:             ev.Thread,
		WorktreePath:       worktreePath,
		SessionID:          sessionID,
		IsResume:           isResume,
		Prompt:             prompt,
		Streaming:          streaming,
		ModelAlias:         ev.ModelAlias,
		AppendSystemPrompt: appendSystemPrompt,
		// #503: parent-issue discussion-only mode.
		DisableEditingParentIssue: isParentIssue,
		// #624: permission mode from label.
		PermissionMode: permissionMode,
	})
	sysevRunnerEnd(err)
	if err != nil {
		switch {
		case errors.Is(err, runner.ErrClaudeAuth401):
			// #158: 401 token refresh race recovery. Sleep inside the threadMutex
			// (this goroutine holds it) so concurrent mentions are serialised
			// during the cooldown (#93 invariant preserved).
			out, err = d.auth401Retry(ctx, ev, worktreePath, sessionID, streaming, appendSystemPrompt)
			if err != nil {
				d.postFallback(ctx, ev, "claude run (auth 401 retry)", err, sessionID)
				return fmt.Errorf("claude run 401 retry %s: %w", ev.Thread.String(), err)
			}
		case errors.Is(err, runner.ErrClaudeSessionLimit):
			// #516: wrap ErrPoolSessionLimit so InReviewCIRunner.updateBackoff
			// can detect session limits via errors.Is on the error returned by
			// Dispatcher.Handle, without importing runner internals.
			slErr := fmt.Errorf("%w: %w", ErrPoolSessionLimit, err)
			d.postFallback(ctx, ev, "pool session limit", slErr, sessionID)
			// #517: record session_limit_only so the Detection Log distinguishes
			// garbage turns from genuine completions.
			d.detection.RecordSkipReason(ctx, ev.detectionKind(), ev.detectionExternalID(), detectionevent.SkipReasonSessionLimitOnly)
			return fmt.Errorf("claude run %s: %w", ev.Thread.String(), slErr)
		case !errors.Is(err, runner.ErrBotRunNoAction):
			// #50 salvage: distinguish "claude exited cleanly but did
			// nothing visible" from a hard failure. The former is the only
			// shape worth retrying — every other error (timeout, exec crash,
			// resume-of-stale-session) means the user is staring at a silent
			// thread for reasons a second `claude -p --resume` would not
			// help with. We bail to fallback in those cases without spending
			// another claude turn.
			d.postFallback(ctx, ev, "claude run", err, sessionID)
			return fmt.Errorf("claude run %s: %w", ev.Thread.String(), err)
		default:
			out, err = d.salvageRetry(ctx, ev, worktreePath, sessionID, streaming, ev.ModelAlias)
			if err != nil {
				d.postFallback(ctx, ev, "claude salvage retry", err, sessionID)
				return fmt.Errorf("claude salvage retry %s: %w", ev.Thread.String(), err)
			}
		}
	}

	if out.Reply == "" {
		// Empty reply on the success path means claude self-acted via
		// Bash (record-action.sh saw `gh issue comment`, `git push`, …)
		// — the user already sees an action on GitHub, so re-posting
		// would just be a duplicate. We still record the turn so the
		// throttle and cost-cap counters reflect the work that ran.
		d.recordTurn(ctx, ev, quotaMode, state, throttleDecision, out)
		slog.InfoContext(ctx, "bot dispatch: claude self-acted (no reply to post)",
			"thread", ev.Thread.String(),
			"quota_mode", string(quotaMode),
			"streaming", streaming,
			"model_alias", ev.ModelAlias,
			"comment_id", ev.CommentID,
			"session", sessionID,
			"resume", isResume,
			"exit_code", out.ExitCode,
			"input_tokens", out.InputTokens,
			"output_tokens", out.OutputTokens,
		)
		return nil
	}

	// #264 decision 3: when PR Ops claude edits files but does not commit
	// them (i.e. forgot to `git push`), append a `git diff --stat` footer
	// to the reply so the human sees the dangling edits. PR Ops only —
	// Q&A / Issue Ops should never modify the worktree, so a dirty tree
	// there is a different kind of bug (out of scope for this hint).
	replyBody := out.Reply
	if streaming {
		if footer := dirtyWorktreeFooter(ctx, worktreePath); footer != "" {
			replyBody += footer
		}
	}

	if err := d.postReply(ctx, ev, source, replyBody, sessionID); err != nil {
		// We still managed to compute a reply but couldn't post it. Try
		// the fallback so the user knows something went wrong.
		d.postFallback(ctx, ev, "comment post", err, sessionID)
		return fmt.Errorf("post reply %s: %w", source.String(), err)
	}

	// #236: gate close — pool's GitHub post succeeded. From here #221's
	// on-demand fallback must NOT re-post for this comment_id even if
	// the pool process dies after this line (PoC #233 race window).
	d.markMentionResponded(ctx, ev.CommentID)

	// #429: after a successful command-board turn, scan the reply for newly
	// created issue URLs and attach each one to the Projects v2 board with
	// Status=Backlog. Best-effort — failures are logged but do not abort.
	if isCommandBoard {
		d.attachNewIssues(ctx, ev, out.Reply)
	}

	d.recordTurn(ctx, ev, quotaMode, state, throttleDecision, out)

	slog.InfoContext(ctx, "bot dispatch: replied",
		"thread", ev.Thread.String(),
		"event", "bot.dispatch.replied",
		"quota_mode", string(quotaMode),
		"streaming", streaming,
		"model_alias", ev.ModelAlias,
		"comment_id", ev.CommentID,
		"session", sessionID,
		"resume", isResume,
		"exit_code", out.ExitCode,
		"input_tokens", out.InputTokens,
		"output_tokens", out.OutputTokens,
	)
	d.events.Record(ctx, ev.Thread, "bot.dispatch.replied",
		WithEventActor("bot"),
		WithEventCommentID(ev.CommentID),
		WithEventBody(out.Reply),
	)
	return nil
}

// dispatchSlashCommand routes a slash command to its handler and reports
// whether the command was recognised. If ev.SlashCmd is empty or does not
// match any known command, handled is false and err is nil — the caller
// must continue to the normal Q&A / pool path.
func (d *Dispatcher) dispatchSlashCommand(ctx context.Context, ev MentionEvent) (handled bool, err error) {
	switch ev.SlashCmd {
	case "clear":
		// #326: /clear resets the thread's Claude session so the next mention
		// starts a blank conversation. Host-side only — no sandbox, no claude,
		// no guard/cost-cap machinery (same rationale as /codereset).
		return true, d.handleClear(ctx, ev)

	case "codereset":
		// #78: host-side worktree reset — does NOT spawn a sandbox or call
		// claude and does NOT participate in guard / cost-cap / session
		// machinery (DoD: 回数制限なし). Routed before the Q&A pipeline so
		// codereset stays a pure side effect.
		return true, d.handleCodereset(ctx, ev)

	case "clarify":
		// #410: manual specification review. Host-side only path: no guard /
		// cost-cap, no status flip. Status-independent.
		return true, d.handleClarify(ctx, ev)

	case "nissue":
		// #464: creates a new GitHub Issue from the thread context.
		// Host-side orchestration only: no guard / cost-cap accounting.
		// Status-independent — works from any thread status.
		return true, d.handleNIssue(ctx, ev)

	case "retry":
		// #195: /retry flips the item status Failed → Ready. Must run before
		// quotaModeFromStatus because StatusFailed is not a mapped quota mode.
		// Cooldown uses the QuotaModeQA bucket.
		//
		// #252: /retry force archives per-issue worktrees (including dirty ones)
		// before the status flip so worktree_qa_dirty and friends can be
		// cleared from GitHub without the user shelling into the daemon host.
		if strings.EqualFold(strings.TrimSpace(ev.SlashArgs), "force") {
			return true, d.handleRetryForce(ctx, ev)
		}
		return true, d.handleRetry(ctx, ev)

	default:
		return false, nil
	}
}

// runSlashBodyQA runs ev.SlashBody as a standalone Q&A turn before the
// slash command handler executes (#463 body-先行). It resolves the
// worktree and session, builds a prompt from the body text, calls
// d.runner.Run, and posts the reply.
//
// On success the caller proceeds to the slash command handler.
// On any error the caller fires bot.slash_body.failed and skips the
// slash command (fail-fast).
func (d *Dispatcher) runSlashBodyQA(ctx context.Context, ev MentionEvent) error {
	var installToken string
	if d.tokenSource != nil {
		tok, err := d.tokenSource.InstallationTokenWithMinTTL(ctx, botWorktreeTokenMinTTL)
		if err != nil {
			return fmt.Errorf("slash body token mint: %w", err)
		}
		installToken = tok
	}

	worktreePath, err := d.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID, installToken)
	if err != nil {
		return fmt.Errorf("slash body worktree resolve: %w", err)
	}

	sessionID, isResume, err := d.sessions.Acquire(ctx, ev.Thread, worktreePath)
	if err != nil {
		return fmt.Errorf("slash body session acquire: %w", err)
	}

	// Build a synthetic mention event with Body = SlashBody so BuildPrompt
	// renders the body text as the user's message for this Q&A turn.
	bodyEv := ev
	bodyEv.Body = ev.SlashBody
	bodyEv.SlashCmd = ""
	bodyEv.SlashArgs = ""
	bodyEv.SlashBody = ""

	prompt := BuildPrompt(IssueContext{
		Thread:  ev.Thread,
		Trigger: bodyEv,
	})

	streaming := ev.ItemStatusOptionID == config.StatusInReview

	runnerTarget := int64(ev.Thread.Number)
	sysevEnd := d.sysev.Start(ctx, "runner.Run", sysevent.ScopeIssue,
		ev.Thread.NameWithOwner, &runnerTarget, nil)
	out, err := d.runner.Run(ctx, BotRunInput{
		Thread:       ev.Thread,
		WorktreePath: worktreePath,
		SessionID:    sessionID,
		IsResume:     isResume,
		Prompt:       prompt,
		Streaming:    streaming,
		ModelAlias:   ev.ModelAlias,
	})
	sysevEnd(err)
	if err != nil {
		return fmt.Errorf("slash body runner: %w", err)
	}

	if out.Reply != "" {
		source := ev.ResolvedSource()
		if postErr := d.postReply(ctx, bodyEv, source, out.Reply, ""); postErr != nil {
			return fmt.Errorf("slash body post reply: %w", postErr)
		}
	}

	return nil
}

// auth401Cooldown is the sleep between 401 detection and the --resume retry.
// Production uses 5 s (enough for the token refresh race to settle without
// burning the 200k-token cache TTL). Tests override this via shortenAuth401Cooldown.
var auth401Cooldown = 5 * time.Second

// auth401Retry handles the #158 token refresh race: when the first Run returns
// ErrClaudeAuth401, this method retries up to 2 times with --resume so the
// new claude process re-reads ~/.claude/.credentials.json with the latest token.
//
// The sleep runs inside the per-thread mutex (the caller holds it via
// Handle's defer mu.Unlock) so concurrent mentions are serialised during the
// cooldown — keeping the #93 invariant.
func (d *Dispatcher) auth401Retry(ctx context.Context, ev MentionEvent, worktreePath, sessionID string, streaming bool, appendSystemPrompt string) (BotRunOutput, error) {
	const maxRetries = 2
	var (
		out BotRunOutput
		err error
	)
	for attempt := 1; attempt <= maxRetries; attempt++ {
		slog.WarnContext(ctx, "bot dispatch: 401 auth error, sleeping before --resume retry",
			"thread", ev.Thread.String(),
			"session", sessionID,
			"retry_attempt", attempt,
		)
		time.Sleep(auth401Cooldown)
		out, err = d.runner.Run(ctx, BotRunInput{
			Thread:             ev.Thread,
			WorktreePath:       worktreePath,
			SessionID:          sessionID,
			IsResume:           true,
			Prompt:             ev.Body,
			Streaming:          streaming,
			ModelAlias:         ev.ModelAlias,
			AppendSystemPrompt: appendSystemPrompt,
		})
		if err == nil || !errors.Is(err, runner.ErrClaudeAuth401) {
			return out, err
		}
	}
	return out, err
}

// salvageRetry runs a single `claude -p --resume <session>` retry with
// a constrained prompt (BuildSalvageRetryPrompt) when the first turn
// produced no recorded action. It is called only when the first run
// returned errors.Is(err, runner.ErrBotRunNoAction); any other error
// shape (timeout, exec crash, NoActionFlag unconfigured) skips the
// retry path entirely and goes straight to fallback.
//
// The retry shares the same runner abstraction — production timeout,
// sandbox binds, and salvage hooks all apply identically — so a second
// no-op turn surfaces as another ErrBotRunNoAction. The dispatcher
// treats that as terminal: one retry is the budget, and the caller
// will post the generic fallback.
func (d *Dispatcher) salvageRetry(ctx context.Context, ev MentionEvent, worktreePath, sessionID string, streaming bool, modelAlias string) (BotRunOutput, error) {
	slog.WarnContext(ctx, "bot dispatch: no action recorded on first turn, attempting salvage retry",
		"thread", ev.Thread.String(),
		"session", sessionID,
		"comment_id", ev.CommentID,
	)
	return d.runner.Run(ctx, BotRunInput{
		Thread:       ev.Thread,
		WorktreePath: worktreePath,
		SessionID:    sessionID,
		IsResume:     true,
		Prompt:       BuildSalvageRetryPrompt(ev),
		Streaming:    streaming,
		ModelAlias:   modelAlias,
	})
}

// dispatchViaPool routes the mention through pool.Manager.DispatchWithFallback.
// The pool path skips dispatcher-side worktree / session resolution because
// the pool's spawner owns those; the FallbackFunc closure performs the
// classic resolve chain only when the pool declines the turn (Absent →
// lazy warm failed, Alive but proc died mid-turn, or Dying / Dead).
//
// PR-B2 minimal viable: salvage retry, auth401 retry, and
// AppendSystemPrompt injection are intentionally not threaded through the
// pool path. The pool spawner sets --append-system-prompt at process exec
// time (so per-turn changes aren't possible without restarting the
// process), and the #221 fallback is the safety net for hard failures —
// reverting to a second salvage turn against the same dead pool would
// just double the latency.
func (d *Dispatcher) dispatchViaPool(
	ctx context.Context,
	ev MentionEvent,
	quotaMode QuotaMode,
	state QuotaState,
	throttleDecision ThrottleDecision,
	streaming bool,
) error {
	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		err := fmt.Errorf("invalid NameWithOwner %q", ev.Thread.NameWithOwner)
		d.postFallback(ctx, ev, "pool key parse", err, "")
		return fmt.Errorf("pool dispatch %s: %w", ev.Thread.String(), err)
	}
	poolKey := pool.Key{
		Owner:       owner,
		Repo:        repo,
		IssueNumber: ev.Thread.Number,
		Phase:       phaseForStreaming(streaming),
	}

	// #222: opt-in pool restart when the incoming mention's mode differs
	// from the last one served on this pool. The destroy is synchronous
	// — DispatchWithFallback below will see Absent and lazy-warm a fresh
	// process. When the flag is off we still record the new mode so a
	// later flag-on switch has the right "last" value.
	d.maybeRestartOnModeSwitch(ctx, poolKey, quotaMode)

	// #222: always-on preamble. Prepended to every pool turn (and to
	// the fallback closure's resume call below — the closure captures
	// `prompt` by reference) so the sticky session does not carry prior
	// mode reasoning into the new turn.
	prompt := WithModePreamble(BuildPrompt(IssueContext{
		Thread:  ev.Thread,
		Trigger: ev,
		// #435 案1: pool turns are always implementation workflows (streaming).
		// Guard every pool turn: the long-running process has session history
		// and ExitPlanMode could have been entered in a prior turn.
		ExitPlanModeGuard: streaming,
	}))
	// #355/#346: command-board issues must not produce direct PRs.
	// 1) Prompt-level: append the no-direct-PR footer (covers both pool
	//    turn and the fallback closure, which captures `prompt` by ref).
	// 2) Tool-level (#346 follow-up): the fallback path additionally
	//    routes the turn into discussion-only mode by passing
	//    DisableEditing through to RunBot — that flag deterministically
	//    blocks Edit/Write/NotebookEdit and PR-write Bash patterns even
	//    if the model ignores the footer or the user explicitly asks for
	//    a PR. The pool path stays prompt-only because its long-lived
	//    process cannot accept per-turn --disallowed-tools.
	//
	// Detection precedence: static env list (legacy, cheap, in-memory)
	// → label-based checker (#346: dynamic, REST + TTL cache). The static
	// list keeps daemonised deployments working through the migration
	// window even if the checker is unavailable.
	isCommandBoard := slices.Contains(d.commandBoardIssueNumbers, ev.Thread.Number)
	if !isCommandBoard && d.commandBoardChecker != nil {
		isCommandBoard = d.commandBoardChecker.IsCommandBoard(ctx, ev.Thread)
	}
	if isCommandBoard {
		prompt += noDirectPRFooter
	}

	// #503: parent-issue detection. Checked after command-board so both
	// detections are independent; parent-issue footer takes precedence when
	// both apply (parent-issue is more restrictive).
	isParentIssue := d.parentIssueChecker != nil && d.parentIssueChecker.IsParentIssue(ctx, ev.Thread)
	if isParentIssue {
		prompt += noDirectImplementationFooter
	}

	// #624: resolve permission mode for the fallback path (closure captures).
	poolPermissionMode := resolvePermissionMode(ctx, d.permissionModeResolver, ev.Thread)

	source := ev.ResolvedSource()

	// Closure captures the bot-side dependencies the on-demand resume path
	// needs. It is invoked at most once per Dispatch call (DispatchWithFallback
	// either serves the turn from the pool OR calls fallback, never both).
	fallback := func(fbCtx context.Context, _ pool.Key, _ string) (pool.Result, error) {
		var installToken string
		if d.tokenSource != nil {
			tok, mintErr := d.tokenSource.InstallationTokenWithMinTTL(fbCtx, botWorktreeTokenMinTTL)
			if mintErr != nil {
				return pool.Result{Err: mintErr, ErrorStage: pool.ErrorStageTokenMint}, fmt.Errorf("installation token mint: %w", mintErr)
			}
			installToken = tok
		}
		worktreePath, err := d.worktrees.Resolve(fbCtx, ev.Thread, ev.ItemStatusOptionID, installToken)
		if err != nil {
			return pool.Result{Err: err, ErrorStage: pool.ErrorStageWorktreeResolve}, fmt.Errorf("worktree resolve: %w", err)
		}
		sessionID, isResume, err := d.sessions.Acquire(fbCtx, ev.Thread, worktreePath)
		if err != nil {
			return pool.Result{Err: err, ErrorStage: pool.ErrorStageSessionAcquire}, fmt.Errorf("session acquire: %w", err)
		}
		out, runErr := d.runner.Run(fbCtx, BotRunInput{
			Thread:       ev.Thread,
			WorktreePath: worktreePath,
			SessionID:    sessionID,
			IsResume:     isResume,
			Prompt:       prompt,
			Streaming:    streaming,
			ModelAlias:   ev.ModelAlias,
			// #364 G1: surface the pool phase so RunBot can resolve the
			// same opus default the pool would have used. Without this,
			// a `@s` mention (ModelAlias="") falling back here would
			// silently run as Sonnet instead of QA-pool's Opus default.
			PoolPhase:      poolKey.Phase.String(),
			ResumeFallback: true,
			// #346: route command-board mentions into discussion-only
			// mode. See the prompt-level branch above for the layered
			// defense rationale.
			DisableEditing: isCommandBoard,
			// #503: route parent-issue mentions into discussion-only mode.
			// Takes precedence over DisableEditing when both are true.
			DisableEditingParentIssue: isParentIssue,
			// #624: permission mode from label (resolved before closure).
			PermissionMode: poolPermissionMode,
		})
		if runErr != nil {
			return pool.Result{Err: runErr, ErrorStage: pool.ErrorStageRunner}, runErr
		}
		return pool.Result{AssistantText: out.Reply}, nil
	}

	runnerTarget := int64(ev.Thread.Number)
	sysevEnd := d.sysev.Start(ctx, "pool.DispatchWithFallback", sysevent.ScopeIssue,
		ev.Thread.NameWithOwner, &runnerTarget,
		map[string]any{"permission_mode": permissionModeLogValue(poolPermissionMode)})
	dispatchStart := d.now()
	res, src, dispErr := d.pool.DispatchWithFallback(ctx, poolKey, prompt, fallback, pool.DispatchHooks{
		Breaker: d.breaker,
	})
	dispatchElapsed := d.now().Sub(dispatchStart).Seconds()
	sysevEnd(dispErr)
	d.poolMetrics.ObserveTurnDuration(poolKey, string(quotaMode), dispatchElapsed)
	if dispErr != nil {
		if errors.Is(dispErr, pool.ErrBreakerOpen) {
			d.postFallback(ctx, ev, "pool breaker open", dispErr, "")
			return fmt.Errorf("pool breaker open %s: %w", ev.Thread.String(), dispErr)
		}
		stage := "pool dispatch"
		if res.ErrorStage != "" {
			stage = res.ErrorStage
		}
		d.postFallback(ctx, ev, stage, dispErr, "")
		return fmt.Errorf("pool dispatch %s (source=%s, stage=%s): %w", ev.Thread.String(), src, stage, dispErr)
	}

	// #457: session limit — Claude hit its context-length or turn-count cap
	// inside the pool process. This turn did no useful work; do NOT call
	// recordTurn so it does not consume the per-window quota. The partial
	// AssistantText (if any) must not be posted to GitHub.
	// #516: wrap ErrPoolSessionLimit so InReviewCIRunner.updateBackoff can
	// detect session limits via errors.Is without importing runner internals.
	if res.IsSessionLimit {
		sessionLimitErr := fmt.Errorf("%w: pool process hit session limit (source=%s)", ErrPoolSessionLimit, src)
		d.postFallback(ctx, ev, "pool session limit", sessionLimitErr, "")
		// #517: record session_limit_only so the Detection Log distinguishes
		// garbage turns from genuine completions.
		d.detection.RecordSkipReason(ctx, ev.detectionKind(), ev.detectionExternalID(), detectionevent.SkipReasonSessionLimitOnly)
		return fmt.Errorf("pool session limit %s: %w", ev.Thread.String(), sessionLimitErr)
	}

	if res.AssistantText == "" {
		// Pool path does not enable the per-turn record-action.sh hook
		// (salvage is OFF for pool per #231 Decision Log #4), so an
		// empty AssistantText is never "claude self-acted" — it's
		// always a degenerate turn. Post the generic fallback so the
		// user gets feedback.
		emptyErr := fmt.Errorf("assistant text empty (source=%s)", src)
		d.postFallback(ctx, ev, "pool empty reply", emptyErr, "")
		return fmt.Errorf("pool empty reply %s: %w", ev.Thread.String(), emptyErr)
	}

	// #280 / #276: last-resort guard — block raw Anthropic API error text from
	// reaching GitHub. This catches any path (current or future) that lets a
	// "Failed to authenticate. API Error: ..." or similar internal error slip
	// through as AssistantText. The IsAuth401 path above should have already
	// redirected these, but a belt-and-suspenders check is cheap.
	if isRawAPIError(res.AssistantText) {
		rawErr := fmt.Errorf("pool returned raw API error text, blocked from GitHub (source=%s)", src)
		slog.WarnContext(ctx, "pool: raw API error guard triggered",
			"thread", ev.Thread.String(), "source", src.String())
		d.postFallback(ctx, ev, "pool raw api error", rawErr, "")
		return fmt.Errorf("pool raw api error %s: %w", ev.Thread.String(), rawErr)
	}

	if err := d.postReply(ctx, ev, source, res.AssistantText, ""); err != nil {
		d.postFallback(ctx, ev, "pool comment post", err, "")
		return fmt.Errorf("pool post reply %s: %w", source.String(), err)
	}

	mentionElapsed := d.now().Sub(dispatchStart).Seconds()
	d.poolMetrics.ObserveMentionLatency(poolKey, string(quotaMode), mentionElapsed)
	if len(res.RawResult) > 0 {
		usage := metrics.ParseUsage(res.RawResult)
		d.poolMetrics.OnTokenUsage(poolKey, "input", usage.InputTokens)
		d.poolMetrics.OnTokenUsage(poolKey, "output", usage.OutputTokens)
		d.poolMetrics.OnTokenUsage(poolKey, "cache_read", usage.CacheReadInputTokens)
		d.poolMetrics.OnTokenUsage(poolKey, "cache_creation", usage.CacheCreationInputTokens)
	}

	d.markMentionResponded(ctx, ev.CommentID)

	// #429: attach any newly created issues mentioned in the pool reply to
	// the Projects v2 board with Status=Backlog. Best-effort — same
	// rationale as the non-pool path above.
	if isCommandBoard {
		d.attachNewIssues(ctx, ev, res.AssistantText)
	}

	// Token counters are not surfaced by pool.Result yet (PR-B2 ships
	// without parsing Result.RawResult). Zero values preserve cost-cap
	// state and still advance the throttle window via lastResponseAt.
	d.recordTurn(ctx, ev, quotaMode, state, throttleDecision, BotRunOutput{})

	slog.InfoContext(ctx, "bot dispatch: pool replied",
		"thread", ev.Thread.String(),
		"event", "bot.dispatch.replied",
		"pool_source", src.String(),
		"quota_mode", string(quotaMode),
		"streaming", streaming,
		"model_alias", ev.ModelAlias,
		"comment_id", ev.CommentID,
		"pool_phase", poolKey.Phase.String(),
		// #223 structured-log additions: pool_id is the canonical key
		// rendered as <owner>/<repo>#<issue>:<phase>, issue_number /
		// phase / mention_id are spelled out so log-aggregation queries
		// don't have to parse pool_id. turn_index is not tracked on the
		// pool layer yet — the metric histogram captures the per-turn
		// duration distribution instead.
		"pool_id", poolIDFromKey(poolKey),
		"issue_number", poolKey.IssueNumber,
		"phase", poolKey.Phase.String(),
		"mention_id", ev.CommentID,
		"mention_latency_seconds", mentionElapsed,
		"turn_duration_seconds", dispatchElapsed,
	)
	d.events.Record(ctx, ev.Thread, "bot.dispatch.replied",
		WithEventActor("bot"),
		WithEventCommentID(ev.CommentID),
		WithEventBody(res.AssistantText),
	)
	return nil
}

// maybeRestartOnModeSwitch is the #222 (b) implementation. It compares
// the incoming quotaMode against the last one served on poolKey and, when
// they differ AND the operator opted in via PoolRestartOnModeSwitch,
// destroys the pool synchronously so the next DispatchWithFallback lazy-
// warms a fresh process. Always stores newMode at the end so a later
// flag-on switch detects against a current baseline.
//
// Why store unconditionally: the dispatcher must record the new mode
// regardless of whether the flag is on, because flipping the flag at
// runtime should detect against "what was actually most recently served,"
// not against a stale entry that pre-dated the flag flip. The destroy is
// the *only* part that's flag-gated.
//
// Destroy errors are swallowed: pool.Manager.Destroy is idempotent and
// returns CloseReport (not error); a stuck pool may report ForcedKill,
// but the next DispatchWithFallback's lazy-warm is the recovery path so
// the dispatcher should not abort the turn here.
func (d *Dispatcher) maybeRestartOnModeSwitch(ctx context.Context, poolKey pool.Key, newMode QuotaMode) {
	prevAny, _ := d.lastModeByPool.Load(poolKey)
	prev, _ := prevAny.(QuotaMode)
	defer d.lastModeByPool.Store(poolKey, newMode)
	if prev == "" || prev == newMode {
		return
	}
	if !d.restartOnModeSwitch {
		slog.InfoContext(ctx, "pool: mode switch observed (restart flag off)",
			"event", "bot.dispatch.pool.mode_switch",
			"key", poolKey, "prev_mode", string(prev), "new_mode", string(newMode))
		return
	}
	slog.InfoContext(ctx, "pool: destroying for mode switch",
		"event", "bot.dispatch.pool.mode_switch_restart",
		"key", poolKey, "prev_mode", string(prev), "new_mode", string(newMode))
	d.pool.Destroy(ctx, poolKey, "mode-switch")
}

// poolIDFromKey renders a pool.Key in the colon-separated form #223
// chose for structured-log fields: "owner/repo#42:qa". Distinct from
// pool.Key.String() (which uses "/" before the phase) so log queries can
// fuzz-match either format without colliding with the issue-number "#".
func poolIDFromKey(k pool.Key) string {
	return fmt.Sprintf("%s/%s#%d:%s", k.Owner, k.Repo, k.IssueNumber, k.Phase)
}

// phaseForStreaming maps the dispatcher's streaming flag (derived from
// Project v2 Status, #77) to a pool.Phase. In Review threads (streaming)
// take PhaseReview because they run the long Edit / Bash / `make ci`
// loops that the pool's review-side flow is sized for; everything else
// (Backlog / Discussion / Ready, short Q&A reads) lands on PhaseQA.
func phaseForStreaming(streaming bool) pool.Phase {
	if streaming {
		return pool.PhaseReview
	}
	return pool.PhaseQA
}

// postReply dispatches the assistant reply to the right surface based on
// SourceKind. PR review-line mentions go to
// /pulls/{N}/comments/{review_comment_id}/replies so the answer lands in
// the same diff thread the user asked from; everything else (Issue
// conversation, PR conversation) goes through the standard
// /issues/{N}/comments path. A poster that does not implement
// ReviewReplyPoster silently degrades to the conversation comment — this
// keeps tests that supply a minimal fakePoster passing while production
// (IssueResponseClient) always implements both.
// sessionID is appended as a session footer when non-empty.
func (d *Dispatcher) postReply(ctx context.Context, ev MentionEvent, source ThreadKey, body, sessionID string) error {
	body = runner.AppendSessionFooter(body, sessionID)
	if ev.SourceKind == SourceKindPRReviewLine && ev.ReviewContext.InReplyToID > 0 {
		if rp, ok := d.poster.(ReviewReplyPoster); ok {
			return rp.PostReviewReply(ctx, source, ev.ReviewContext.InReplyToID, body)
		}
		slog.WarnContext(ctx, "bot dispatch: poster does not support review replies, falling back to conversation post",
			"thread", ev.Thread.String(), "source", source.String())
	} else if ev.SourceKind == SourceKindPRReviewLine && ev.CommentID > 0 {
		// Top-level review-line mention (not a reply to an existing
		// thread). GitHub still accepts /comments/{id}/replies with the
		// top-level comment's own id, so use CommentID as the anchor.
		if rp, ok := d.poster.(ReviewReplyPoster); ok {
			return rp.PostReviewReply(ctx, source, ev.CommentID, body)
		}
	}
	target := int64(source.Number)
	sysevEnd := d.sysev.Start(ctx, "issues.PostComment", sysevent.ScopeIssue,
		source.NameWithOwner, &target, nil)
	postErr := d.poster.Post(ctx, source, runner.FormatReplyTo(body, ev.HTMLURL))
	sysevEnd(postErr)
	return postErr
}

// threadMutex returns the per-thread *sync.Mutex for the given key,
// creating it if necessary. The mutex lives for the lifetime of the
// Dispatcher; it is never removed (threads are finite in practice and
// the overhead is negligible). Callers Lock() it to serialise concurrent
// mentions on the same thread as a FIFO queue (#339) and Unlock via defer
// to release when done.
func (d *Dispatcher) threadMutex(key ThreadKey) *sync.Mutex {
	v, _ := d.processingLocks.LoadOrStore(key.String(), &sync.Mutex{})
	return v.(*sync.Mutex)
}

// checkGuards is the throttle + cost-cap gate. It returns the loaded
// per-(thread, mode) quota state (so Handle does not have to re-read it),
// a gateOK flag signalling whether the dispatcher should proceed, and the
// throttle decision (carried forward so recordTurn can persist the
// rolled-over window). When Guard is nil — callers exercising the legacy
// unguarded path in tests — the gate is a no-op.
//
// skipCooldown bypasses the ThrottleSkipCooldown check for mentions that
// waited in the FIFO queue (#339): if a mention was serialised behind an
// in-flight one, the cooldown from that run must not drop it.
func (d *Dispatcher) checkGuards(ctx context.Context, ev MentionEvent, mode QuotaMode, skipCooldown bool) (QuotaState, bool, ThrottleDecision, error) {
	qkey := QuotaKey{Thread: ev.Thread, Mode: mode}
	state := QuotaState{Key: qkey}
	allowDecision := ThrottleDecision{Action: ThrottleAllow}
	if d.guard == nil {
		return state, true, allowDecision, nil
	}

	loaded, _, err := d.guard.GetQuota(ctx, qkey)
	if err != nil {
		// A guard read failure is not fatal: failing closed would silently
		// black-hole the user's mention. Log and proceed without throttle
		// state — the next successful read will catch up.
		slog.WarnContext(ctx, "bot dispatch: guard read failed, proceeding without throttle",
			"thread", ev.Thread.String(), "mode", string(mode), "error", err)
		return state, true, allowDecision, nil
	}
	state = loaded

	throttle := d.throttleFor(mode)
	costCap := d.costCapFor(mode)

	// Cost cap fires before throttle so a frozen-thread mention does not
	// burn a turn slot.
	costDecision := costCap.Check(state)
	if costDecision.Action != CostCapAllow {
		now := d.now()
		if costDecision.Action == CostCapSkipNotify {
			notice := runner.FormatReplyTo(FormatCostCapNotice(costCap, state), ev.HTMLURL)
			if err := d.poster.Post(ctx, ev.ResolvedSource(), notice); err != nil {
				slog.WarnContext(ctx, "bot dispatch: cost cap notice post failed",
					"thread", ev.Thread.String(), "mode", string(mode), "error", err)
			} else if err := d.guard.MarkQuotaCostCap(ctx, qkey, now); err != nil {
				slog.WarnContext(ctx, "bot dispatch: mark cost cap notified failed",
					"thread", ev.Thread.String(), "mode", string(mode), "error", err)
			}
		}
		slog.InfoContext(ctx, "bot dispatch: skipped (cost cap)",
			"thread", ev.Thread.String(),
			"mode", string(mode),
			"comment_id", ev.CommentID,
			"breach", costDecision.BreachField,
			"action", costDecision.Action,
		)
		return state, false, allowDecision, nil
	}

	now := d.now()
	throttleDecision := throttle.Check(state, now)
	switch throttleDecision.Action {
	case ThrottleSkipCooldown:
		// #339: a mention that waited in the FIFO queue must not be dropped
		// by the cooldown from the run it was queued behind — promote it to
		// allow so the queue actually delivers it.
		// #412 案D: user-origin mentions bypass cooldown regardless of queue
		// state so a mention posted while the bot was busy is never dropped.
		if skipCooldown {
			bypassReason := "queued"
			if !ev.AutoTriggered {
				bypassReason = "user-origin"
			}
			slog.InfoContext(ctx, "bot dispatch: cooldown bypassed",
				"reason", bypassReason,
				"thread", ev.Thread.String(),
				"mode", string(mode),
				"comment_id", ev.CommentID,
			)
			throttleDecision = ThrottleDecision{Action: ThrottleAllow, Reason: bypassReason}
			break
		}
		// #87: silent-drop is intentional (the cooldown exists precisely
		// to avoid piling up replies during a burst), but the user needs
		// SOME signal that the mention reached the bot. A reply comment
		// would defeat the purpose — a reaction is the lightest possible
		// surface. We post it BEFORE returning gateOK=false so the
		// existing skip path (no claude run, no comment) is preserved.
		d.tryReactCooldown(ctx, ev)
		// #413: compute observability fields before logging and recording.
		cooldownRemaining := throttle.Cooldown - now.Sub(state.LastResponseAt)
		mentionVsLastResp := ev.CreatedAt.Sub(state.LastResponseAt)
		slog.InfoContext(ctx, "bot dispatch: skipped (cooldown)",
			"thread", ev.Thread.String(),
			"mode", string(mode),
			"comment_id", ev.CommentID,
			"last_response_at", state.LastResponseAt,
			"cooldown_remaining_sec", cooldownRemaining.Seconds(),
			"mention_created_at", ev.CreatedAt,
			"mention_vs_last_response_sec", mentionVsLastResp.Seconds(),
		)
		d.events.Record(ctx, ev.Thread, "bot.dispatch.cooldown_dropped",
			WithEventActor("system"),
			WithEventCommentID(ev.CommentID),
			WithEventBody(fmt.Sprintf(
				"mode=%s last_response_at=%s cooldown_remaining_sec=%.0f mention_created_at=%s mention_vs_last_response_sec=%.0f",
				string(mode),
				state.LastResponseAt.UTC().Format(time.RFC3339),
				cooldownRemaining.Seconds(),
				ev.CreatedAt.UTC().Format(time.RFC3339),
				mentionVsLastResp.Seconds(),
			)),
		)
		return state, false, throttleDecision, nil
	case ThrottleSkipTurnCap:
		if !throttleDecision.WarningAlreadyPosted {
			if err := d.poster.Post(ctx, ev.ResolvedSource(), runner.FormatReplyTo(FormatTurnCapWarning(throttle), ev.HTMLURL)); err != nil {
				slog.WarnContext(ctx, "bot dispatch: turn cap warning post failed",
					"thread", ev.Thread.String(), "mode", string(mode), "error", err)
			} else if err := d.guard.MarkQuotaWarning(ctx, qkey, d.now()); err != nil {
				slog.WarnContext(ctx, "bot dispatch: mark warning posted failed",
					"thread", ev.Thread.String(), "mode", string(mode), "error", err)
			}
		}
		slog.InfoContext(ctx, "bot dispatch: skipped (turn cap)",
			"thread", ev.Thread.String(),
			"mode", string(mode),
			"comment_id", ev.CommentID,
			"turns_in_window", state.TurnsInWindow,
		)
		// #517: record skip_reason so the Detection Log can distinguish
		// throttle-dropped turns from genuine completions.
		d.detection.RecordSkipReason(ctx, ev.detectionKind(), ev.detectionExternalID(), detectionevent.SkipReasonThrottleSkipped)
		return state, false, throttleDecision, nil
	}

	return state, true, throttleDecision, nil
}

// recordTurn persists the throttle / cost-cap counters after a successful
// reply. Failures are only logged: we have already posted the reply, so a
// subsequent counter-update error must not surface as a user-facing
// fallback message.
//
// When the throttle decision rolled the 24h window over, warning_posted_at
// is also cleared so the next cap breach posts a fresh warning.
func (d *Dispatcher) recordTurn(ctx context.Context, ev MentionEvent, mode QuotaMode, state QuotaState, decision ThrottleDecision, out BotRunOutput) {
	if d.guard == nil {
		return
	}
	qkey := QuotaKey{Thread: ev.Thread, Mode: mode}
	now := d.now()
	totalIn := state.TotalInputTokens + out.InputTokens
	totalOut := state.TotalOutputTokens + out.OutputTokens
	turns := decision.NextTurnsInWindow
	if turns == 0 {
		// Decision was zero (e.g. throttle disabled because Guard==nil
		// path). Fall back to "this is a single recorded turn".
		turns = state.TurnsInWindow + 1
	}
	windowStart := decision.NextWindowStartedAt
	if windowStart.IsZero() {
		windowStart = state.WindowStartedAt
		if windowStart.IsZero() {
			windowStart = now
		}
	}
	if decision.WindowRolled {
		if err := d.guard.ResetQuotaWindow(ctx, qkey); err != nil {
			slog.WarnContext(ctx, "bot dispatch: reset window failed",
				"thread", ev.Thread.String(), "mode", string(mode), "error", err)
		}
	}
	if err := d.guard.RecordQuotaTurn(ctx, qkey, turns, windowStart, now, totalIn, totalOut); err != nil {
		slog.WarnContext(ctx, "bot dispatch: record turn failed",
			"thread", ev.Thread.String(), "mode", string(mode), "error", err)
	}
}

// tryReact fires the 👀 reaction add and swallows the result into a warn
// log. Reactor==nil (legacy tests / pre-#46 wiring) is a no-op. The call
// is sync so the reaction lands before the Q&A run begins — running it on
// a goroutine would create a race where a fast claude run posts the reply
// before GitHub sees the reaction, defeating the "拾われた" feedback.
func (d *Dispatcher) tryReact(ctx context.Context, ev MentionEvent) {
	if d.reactor == nil {
		return
	}
	if err := d.reactor.AddMentionReaction(ctx, ev); err != nil {
		slog.WarnContext(ctx, "bot dispatch: add mention reaction failed",
			"thread", ev.Thread.String(),
			"source_kind", string(ev.SourceKind),
			"comment_id", ev.CommentID,
			"error", err,
		)
	}
}

// reactEntry fires the 👀 reaction at Handle() entry and returns the error
// to the caller for fail-stop handling (#514 Decision Log #2). Unlike
// tryReact, errors are not swallowed — the caller must invoke
// markMentionFailed + return on error.
func (d *Dispatcher) reactEntry(ctx context.Context, ev MentionEvent) error {
	if d.reactor == nil {
		return nil
	}
	if err := d.reactor.AddMentionReaction(ctx, ev); err != nil {
		slog.WarnContext(ctx, "bot dispatch: entry reaction failed (fail-stop)",
			"thread", ev.Thread.String(),
			"source_kind", string(ev.SourceKind),
			"comment_id", ev.CommentID,
			"error", err,
		)
		return err
	}
	return nil
}

// tryReactCooldown fires the 😕 reaction on a cooldown-skipped mention so
// the user sees that the mention was received but throttled (#87).
// Reactor==nil (legacy tests / pre-#46 wiring) is a no-op. Failures are
// swallowed into a warn log — the silent-drop must still take effect even
// when GitHub returns 5xx on the reaction endpoint.
func (d *Dispatcher) tryReactCooldown(ctx context.Context, ev MentionEvent) {
	if d.reactor == nil {
		return
	}
	if err := d.reactor.AddCooldownReaction(ctx, ev); err != nil {
		slog.WarnContext(ctx, "bot dispatch: add cooldown reaction failed",
			"thread", ev.Thread.String(),
			"source_kind", string(ev.SourceKind),
			"comment_id", ev.CommentID,
			"error", err,
		)
	}
}

// postFallback attempts to post the user-facing warning. Errors here are
// only logged; we cannot retry indefinitely and there is no further
// channel to surface the failure to the user. The fallback always lands
// on ev.ResolvedSource so PR-direct mentions get their answer on the PR
// thread instead of the (silent) parent Issue.
// sessionID is appended as a session footer when non-empty.
func (d *Dispatcher) postFallback(ctx context.Context, ev MentionEvent, stage string, cause error, sessionID string) {
	slog.WarnContext(ctx, "bot dispatch: stage failed, posting fallback",
		"thread", ev.Thread.String(), "event", "bot.dispatch.stage_failed", "stage", stage, "error", cause)
	d.events.Record(ctx, ev.Thread, "bot.dispatch.stage_failed",
		WithEventActor("system"),
		WithEventCommentID(ev.CommentID),
		WithEventBody(fmt.Sprintf("stage=%s err=%v", stage, cause)),
	)
	if d.poster == nil {
		return
	}
	body := runner.AppendSessionFooter(runner.FormatReplyTo(FormatFallback(stage), ev.HTMLURL), sessionID)
	if err := d.poster.Post(ctx, ev.ResolvedSource(), body); err != nil {
		slog.WarnContext(ctx, "bot dispatch: fallback post failed",
			"thread", ev.Thread.String(), "error", err)
		// #236: nothing landed on GitHub — record FAILED so #221's
		// on-demand fallback can take another swing at the same
		// comment_id without false-positive dedup.
		d.markMentionFailed(ctx, ev.CommentID)
		return
	}
	// #236: a fallback comment IS user-visible — treat the mention as
	// responded so the #221 on-demand fallback does not stack a second
	// fallback notice on top of ours.
	d.markMentionResponded(ctx, ev.CommentID)
}

// markMentionReceived records the mention's first observation. No-op when
// the dispatcher was built without a MentionStore (tests).
func (d *Dispatcher) markMentionReceived(ctx context.Context, ev MentionEvent) {
	if d.mentions == nil || ev.CommentID == 0 {
		return
	}
	if err := d.mentions.MarkReceived(ctx, ev.CommentID, ev.Thread); err != nil {
		slog.WarnContext(ctx, "bot dispatch: mark mention received failed",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID, "error", err)
	}
}

// markMentionInFlight advances the row to IN_FLIGHT. No-op when the
// dispatcher was built without a MentionStore.
func (d *Dispatcher) markMentionInFlight(ctx context.Context, commentID int64) {
	if d.mentions == nil || commentID == 0 {
		return
	}
	if err := d.mentions.MarkInFlight(ctx, commentID); err != nil {
		slog.WarnContext(ctx, "bot dispatch: mark mention in-flight failed",
			"comment_id", commentID, "error", err)
	}
}

// markMentionResponded closes the dedup gate: once committed, the #221
// on-demand fallback observes IsResponded == true and skips. No-op when
// the dispatcher was built without a MentionStore.
func (d *Dispatcher) markMentionResponded(ctx context.Context, commentID int64) {
	if d.mentions == nil || commentID == 0 {
		return
	}
	if err := d.mentions.MarkResponded(ctx, commentID); err != nil {
		slog.WarnContext(ctx, "bot dispatch: mark mention responded failed",
			"comment_id", commentID, "error", err)
	}
}

// markMentionFailed records that we exhausted in-dispatcher recovery
// without putting any comment on GitHub. The #221 on-demand fallback
// observes IsResponded == false on FAILED rows and proceeds.
func (d *Dispatcher) markMentionFailed(ctx context.Context, commentID int64) {
	if d.mentions == nil || commentID == 0 {
		return
	}
	if err := d.mentions.MarkFailed(ctx, commentID); err != nil {
		slog.WarnContext(ctx, "bot dispatch: mark mention failed failed",
			"comment_id", commentID, "error", err)
	}
}

// AcquireSession is the production SessionResolver. It wraps
// SessionManager.GetOrCreate so the dispatcher can tell first-call (no
// row) from resume (row exists).
type acquireSession struct {
	mgr   *SessionManager
	store SessionStore
}

// NewSessionResolver returns a SessionResolver backed by SessionManager.
// Knowing whether a session already existed requires reading the store
// before GetOrCreate creates the row, so the resolver holds both pieces.
func NewSessionResolver(mgr *SessionManager, store SessionStore) SessionResolver {
	return &acquireSession{mgr: mgr, store: store}
}

func (a *acquireSession) Acquire(ctx context.Context, key ThreadKey, worktreePath string) (sessionID string, isResume bool, err error) {
	st, _, err := a.store.Get(ctx, key)
	if err != nil {
		return "", false, fmt.Errorf("session lookup: %w", err)
	}
	// hadSession mirrors GetOrCreate's cache-hit predicate so callers see
	// isResume=false when a worktree rotation forces session_id rotation
	// (#40 re-open). Without the path check the dispatcher would pass
	// `--resume <new-uuid>` to claude — which fails since the new UUID has
	// no JSONL transcript yet.
	hadSession := st.SessionID != "" && st.WorktreePath == worktreePath
	id, err := a.mgr.GetOrCreate(ctx, key, worktreePath)
	if err != nil {
		return "", false, err
	}
	return id, hadSession, nil
}

// NewWorktreeResolver adapts (*WorktreeManager).GetOrCreate to the
// dispatcher's narrower WorktreeResolver interface. The dispatcher does
// not know the PR number (it would require a separate query), so we pass
// 0 — WorktreeManager treats prNumber as informational.
func NewWorktreeResolver(mgr *WorktreeManager) WorktreeResolver {
	return &worktreeResolver{mgr: mgr}
}

type worktreeResolver struct {
	mgr *WorktreeManager
}

func (w *worktreeResolver) Resolve(ctx context.Context, key ThreadKey, status, token string) (string, error) {
	return w.mgr.GetOrCreate(ctx, key, status, 0, token)
}

// isRawAPIError reports whether text appears to be a raw Anthropic API error
// message that must not be posted to GitHub. These strings are internal
// diagnostics; surfacing them as assistant replies leaks implementation
// details to users (#280 / #276).
//
// Only the leading text (after trimming whitespace) is matched. This prevents
// false positives when a legitimate analysis reply quotes the error string
// inside a code fence or mid-paragraph (#541).
func isRawAPIError(text string) bool {
	// Claude CLI emits bare "Failed to authenticate. API Error: ..." as the
	// entire output when authentication fails. A proper analysis reply will
	// have headings, prose, or code fences before any quoted error text, so
	// anchoring to the start reliably distinguishes the two cases.
	return strings.HasPrefix(strings.TrimSpace(text), "Failed to authenticate. API Error:")
}

// resolvePermissionMode returns the claude permission mode for a thread.
// SYMPHONY_AUTO_MODE_DISABLED=1 acts as a kill-switch: forces "" (bypassPermissions)
// regardless of the label (#624).
func resolvePermissionMode(ctx context.Context, resolver PermissionModeResolver, thread ThreadKey) string {
	if os.Getenv("SYMPHONY_AUTO_MODE_DISABLED") == "1" {
		return ""
	}
	if resolver == nil {
		return ""
	}
	return resolver.Resolve(ctx, thread)
}

// permissionModeLogValue converts the internal mode string into a human-readable
// value for sysevent logs ("auto" or "bypass").
func permissionModeLogValue(mode string) string {
	if mode == PermissionModeAuto {
		return "auto"
	}
	return "bypass"
}
