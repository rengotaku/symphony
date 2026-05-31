package bot

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
	"symphony/internal/projects"
	"symphony/internal/sysevent"
)

// ProjectClient is the subset of GitHub Projects v2 operations the bot poller
// needs. It is intentionally narrower than symphony.ProjectClient: the bot
// only reads, and may use a different auth (GitHub App installation token)
// than the existing Projects-driven flow.
type ProjectClient interface {
	FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]projects.Item, error)
}

// RepoCommenter is the subset of *CommentClient the poller depends on for
// the repo-stream poll path adopted in #31. Tests replace this with a fake
// to drive 200/304 paths without HTTP.
type RepoCommenter interface {
	FetchRepoStream(ctx context.Context, repo string, since time.Time, etag string) (*FetchResult, error)
}

// RepoCursorStore is the subset of *RepoStore the poller depends on. Same
// rationale as RepoCommenter: the loop is unit-testable in-process.
type RepoCursorStore interface {
	Get(ctx context.Context, repo string) (RepoCursor, bool, error)
	Upsert(ctx context.Context, c RepoCursor) error
}

// MentionSink consumes detected mentions. The dispatch pipeline added in
// #20 plugs Claude session dispatch here. Returning an error is non-fatal:
// tick logs and moves on so one bad thread cannot stall the whole loop.
type MentionSink interface {
	Handle(ctx context.Context, ev MentionEvent) error
}

// LogSink is the default MentionSink. It just emits a structured log line
// so operators can verify detection in dev.
type LogSink struct{}

// Handle logs the mention at info level and returns nil.
func (LogSink) Handle(ctx context.Context, ev MentionEvent) error {
	slog.InfoContext(ctx, "bot mention detected",
		"thread", ev.Thread.String(),
		"comment_id", ev.CommentID,
		"author", ev.AuthorLogin,
		"url", ev.HTMLURL,
	)
	return nil
}

// PRResolver maps a PR number to its parent Issue number. Wired to
// (*PRParentResolver).ResolveParentIssue in production; tests substitute a
// fake to drive the PR-direct-mention path without GitHub.
type PRResolver interface {
	ResolveParentIssue(ctx context.Context, owner, name string, prNumber int) (issueNumber int, method string, err error)
}

// PRReviewCommenter fetches PR review-line (Files-changed-tab) comments
// from /repos/{owner}/{repo}/pulls/comments. The signature mirrors
// RepoCommenter so the poller can reuse the same 304 / since / ETag
// machinery for both streams.
type PRReviewCommenter interface {
	FetchPRReviewStream(ctx context.Context, repo string, since time.Time, etag string) (*ReviewFetchResult, error)
}

// ProjectItemRepository is the persistence layer for fetched Project v2
// items (#316). The GitHub item poller goroutine writes to it on every
// successful FetchItems response; the downstream goroutines (BacklogRocket,
// ReadyRocket, ReadyFlip, comment polling) read from it
// on their own ticker so a transient FetchItems failure cannot freeze
// Dispatch. *ProjectItemStore satisfies this interface in production;
// tests substitute an in-memory implementation.
type ProjectItemRepository interface {
	Upsert(ctx context.Context, items []Item) error
	SelectByStatus(ctx context.Context, statusOptionID string) ([]Item, error)
	SelectByStatuses(ctx context.Context, statusOptionIDs []string) ([]Item, error)
	MarkRemoved(ctx context.Context, presentIDs []string) error
}

// IssueCloseHandler is dispatched the first time the bot poller observes
// an issue in state=CLOSED (#232). Production wires this to
// pool.Manager.DestroyAllForIssue + worktree.ArchiveReviewWorktrees. The
// poller calls this in a fresh goroutine — implementations must not assume
// the original Poll context survives, and must not block.
type IssueCloseHandler interface {
	HandleIssueClose(ctx context.Context, owner, repo string, issueNumber int)
}

// Poller watches Project v2 items whose Status is Backlog or In Review and
// surfaces them as bot Items. For comment polling (#31) it derives the
// distinct set of repositories from those items and polls each repo's
// /issues/comments stream once per tick — O(repos), not O(threads). Only
// comments that map back to an in-scope thread (Backlog/In Review) are
// dispatched as MentionEvents.
//
// Per parent #12 Decision Log (6) the bot's polling cost scales with the
// number of repositories the project spans, regardless of how many issues
// per repo are in scope. ETag conditional GETs keep steady-state requests
// off the rate limit budget entirely (304 = free).
//
// prResolver and prReviewComments are added by #37 so the poller can
// surface PR-direct mentions: PR conversation comments are mapped to
// their parent Issue's project item (so #29 lock and #19 worktree reuse
// keep working), and PR review-line comments are polled from a parallel
// /pulls/comments stream. Both fields may be nil — when they are, the
// poller behaves exactly as before (#31 path only).
//
// readyFlipDispatcher is added by #159: when non-nil the poller dispatches
// Ready flip daemon runs for items whose Status is Ready.
//
// #410 removed firstThingDispatcher: First thing was replaced by the
// `/clarify` slash command (mention-driven), so the poller no longer needs
// to dispatch status-triggered verification runs.
type Poller struct {
	client   ProjectClient
	cfg      *config.Config
	repos    RepoCursorStore
	comments RepoCommenter
	sink     MentionSink
	// #501: reactor fires 👀 before the event enters the worker queue so users
	// see the ACK even when all workers are busy. Same MentionReactor as the
	// Dispatcher uses; nil disables pre-enqueue reactions (legacy / test path).
	reactor             MentionReactor
	prResolver          PRResolver
	prReviewComments    PRReviewCommenter
	prReviewBodyFetcher PRReviewBodyFetcher
	issuePRLister       IssuePRLister  // #311: Issue thread → linked PR lookup
	prParentCache       map[string]int // "owner/repo#PR" → parent Issue number; per-tick memo
	// #549: per-tick lazy cache of a FRESH-from-GitHub scope map, built the
	// first time a comment resolves to scope_missing within a single
	// runCommentPolling invocation. It guards against the #316 race where a
	// just-added Issue's mention is polled before tickFetchItems writes the
	// item to bot_project_items. refreshedScopeOnce ensures the extra
	// FetchItems costs ≤1 call per tick; refreshedScope holds the result
	// (nil when the fetch failed or returned nothing). Both are reset by
	// resetTickState.
	refreshedScopeOnce      bool
	refreshedScope          map[ThreadKey]Item
	readyFlipDispatcher     ReadyFlipDispatcher
	backlogRocketDispatcher BacklogRocketDispatcher
	readyRocketDispatcher   ReadyRocketDispatcher
	// Worker pool for concurrent mention dispatch (#138, decoupled in #408).
	// workQueue is a bounded channel sized at workerCount * workQueueBufferRatio
	// so submitHandle can enqueue without blocking the detection loop in
	// realistic spikes. workerCount worker goroutines pull from the queue and
	// invoke sink.Handle, providing the actual concurrency cap.
	// inFlightWg tracks every event from the moment submitHandle enqueues it
	// until the worker finishes Handle, so Run() can wait for them on shutdown.
	workQueue   chan workItem
	workerWg    sync.WaitGroup
	workerCount int
	inFlightWg  sync.WaitGroup
	// sysev records lifecycle events for the /system-log UI (#169).
	sysev *sysevent.Recorder
	// detection records GitHub event detection lag for the /detection-log UI (#313).
	detection *detectionevent.Recorder
	// #195: hint posting for unrecognized mentions (24h throttle per issue).
	hintStore  HintStore
	hintPoster CommentPoster
	hintEvents *EventRecorder
	// #481: silent-drop notice posting. When both are non-nil, the poller
	// posts a per-thread 24h-throttled explanation comment whenever an
	// allow-listed author's mention is silently dropped because the parent
	// Issue is not in scope or cannot be resolved. Authors outside
	// BotAllowedAuthors are never notified (see PR #75 rationale).
	silentDropStore  SilentDropNoticeStore
	silentDropPoster CommentPoster
	// nowFn is time.Now in production; overridden in tests.
	nowFn func() time.Time
	// #232: issue close hook + per-daemon-lifetime dedup. closeHandler is
	// nil when the destroy/archive plumbing isn't wired (legacy bot-only
	// config). closeHandled tracks issues we've already dispatched for in
	// this daemon process so a long-running CLOSED row doesn't re-fire
	// every poll tick.
	closeHandler IssueCloseHandler
	closeMu      sync.Mutex
	closeHandled map[string]bool
	// #257: in-flight set for async ready-flip goroutines. readyFlipMu guards
	// readyFlipInFlight so concurrent ticks cannot double-dispatch the same item
	// while its goroutine is still running.
	readyFlipMu       sync.Mutex
	readyFlipInFlight map[string]bool
	// #300: in-flight set for async backlog-rocket goroutines. backlogRocketMu guards
	// backlogRocketInFlight so concurrent ticks cannot double-dispatch the same item
	// while its goroutine is still running.
	backlogRocketMu       sync.Mutex
	backlogRocketInFlight map[string]bool
	// #350: in-flight set for async in-review-ci goroutines. inReviewCIDispatcher
	// injects ci.pass when an In Review PR's CI is failing.
	inReviewCIDispatcher InReviewCIDispatcher
	inReviewCIMu         sync.Mutex
	inReviewCIInFlight   map[string]bool
	// #520: PR body checker. prBodyChecker validates open In Review PR bodies and
	// repairs insufficient ones by running claude -p in the existing worktree.
	prBodyChecker         PRBodyCheckerDispatcher
	prBodyCheckerMu       sync.Mutex
	prBodyCheckerInFlight map[string]bool
	// #316: persistence-backed item store. When wired the GitHub item poller
	// goroutine writes fetched items to bot_project_items on every successful
	// Poll, and each downstream goroutine (BacklogRocket /
	// ReadyRocket / ReadyFlip / comment polling) reads from the DB on its own
	// independent ticker. A transient FetchItems failure no longer blocks
	// dispatch because the DB is the single source of truth.
	//
	// When nil the poller falls back to the pre-#316 in-memory flow:
	// FetchItems errors freeze item-driven processes but comment polling
	// continues with lastKnownItems. This keeps existing unit tests
	// (and the not-yet-wired daemon paths) compiling without churn.
	projectItems ProjectItemRepository
	// #300 fallback: in-memory cache of the last successful Poll. Only used
	// when projectItems is nil so #31 comment polling can survive a single
	// GraphQL ProjectV2 outage. Once #316 wires projectItems in production
	// this field is dead weight; left in place for the pre-#316 callers.
	lastKnownItems []Item
	// #328: context doc sweeper. When non-nil the runSplit goroutine sweeps
	// all in-scope items on each fetchInterval tick and generates context
	// docs for items that do not have them yet (force=false).
	contextDocSweeper *ContextDocSweeper
	// #359: event recorder used by processBacklogRocketItems to pre-check
	// whether a Backlog item has already been fully dispatched (flip event in DB)
	// before launching a goroutine, avoiding redundant API calls across ticks.
	backlogRocketEvents *EventRecorder
}

// NewPoller wires a Poller. Callers control lifecycle: call Run to enter
// the polling loop, or Poll directly for one-shot use (e.g. tests, /once).
//
// repos/comments/sink may be nil — when any of them is nil the poller
// degrades to "items only" mode and skips comment polling entirely. This
// keeps existing #17 callers compiling and lets daemon.go opt in once the
// bot's GitHub App http client is plumbed through.
func NewPoller(client ProjectClient, cfg *config.Config) *Poller {
	return &Poller{client: client, cfg: cfg, sink: LogSink{}, nowFn: time.Now}
}

// WithHintPosting enables 24h-throttled hint comments for unrecognized
// mentions (#195). All three dependencies must be non-nil; pass nil to
// disable hint posting (default — no hint comments will be sent).
func (p *Poller) WithHintPosting(store HintStore, poster CommentPoster, events *EventRecorder) *Poller {
	p.hintStore = store
	p.hintPoster = poster
	p.hintEvents = events
	return p
}

// WithSilentDropNotice enables 24h-throttled explanation comments on
// silent-drop sites (#481). When both dependencies are non-nil, the poller
// posts a per-thread notice whenever an allow-listed author's mention is
// silently dropped because the parent Issue is not in scope or cannot be
// resolved. Authors outside BotAllowedAuthors are never notified (PR #75
// rationale — avoid leaking bot presence to attacker-driven traffic). Pass
// nil to disable (default — no silent-drop notices).
func (p *Poller) WithSilentDropNotice(store SilentDropNoticeStore, poster CommentPoster) *Poller {
	p.silentDropStore = store
	p.silentDropPoster = poster
	return p
}

// WithCommentPolling enables per-repo comment polling. All three
// dependencies must be non-nil. Returns the same poller for chaining.
func (p *Poller) WithCommentPolling(repos RepoCursorStore, comments RepoCommenter, sink MentionSink) *Poller {
	p.repos = repos
	p.comments = comments
	if sink != nil {
		p.sink = sink
	}
	return p
}

// WithReactor wires a MentionReactor for pre-enqueue 👀 reactions (#501).
// When non-nil, submitHandle fires AddMentionReaction in a goroutine before
// placing the event in the worker queue so users see the ACK even when all
// workers are busy. Pass nil to disable (default — legacy / test path).
func (p *Poller) WithReactor(reactor MentionReactor) *Poller {
	p.reactor = reactor
	return p
}

// WithPRDirectMentions wires the PR-direct-mention path (#37). resolver
// maps a PR number to its parent Issue; reviewComments enables the
// /pulls/comments stream for review-line mentions. Pass nil for either to
// disable that half — the conversation-only path still works without
// reviewComments, and the review-line path still works without resolver
// if all comments resolve via cache.
func (p *Poller) WithPRDirectMentions(resolver PRResolver, reviewComments PRReviewCommenter) *Poller {
	p.prResolver = resolver
	p.prReviewComments = reviewComments
	return p
}

// WithPRReviewBodyMentions wires the /pulls/{n}/reviews polling path (#137).
// When non-nil the poller fetches review submission bodies for every PR in
// scope each tick and dispatches matching mentions as SourceKindPRReviewBody
// events. Pass nil to keep the pre-#137 behaviour (review bodies are ignored).
func (p *Poller) WithPRReviewBodyMentions(fetcher PRReviewBodyFetcher) *Poller {
	p.prReviewBodyFetcher = fetcher
	return p
}

// WithIssuePRLookup wires the bot_issue_prs reverse lookup (#311) so the
// review-submission poller can find PRs linked to in-scope Issues even when
// those PRs are not registered in the GitHub Project as Project items.
// Pass nil to disable the lookup (pre-#311 fallback: only PR items in scope
// are fetched).
func (p *Poller) WithIssuePRLookup(lister IssuePRLister) *Poller {
	p.issuePRLister = lister
	return p
}

// WithReadyFlipDispatcher wires the Ready flip daemon runner (#159). When non-nil
// the poller dispatches a daemon run for every item that transitions into Ready status.
func (p *Poller) WithReadyFlipDispatcher(d ReadyFlipDispatcher) *Poller {
	p.readyFlipDispatcher = d
	return p
}

// WithBacklogRocketDispatcher wires the Backlog 🚀 reaction handler (#206).
// When non-nil the poller dispatches a Phase 1 run for every Backlog item so
// the runner can add the skip-tasks marker and flip status to Ready.
func (p *Poller) WithBacklogRocketDispatcher(d BacklogRocketDispatcher) *Poller {
	p.backlogRocketDispatcher = d
	return p
}

// WithBacklogRocketEvents wires the event recorder used by processBacklogRocketItems
// to skip Backlog items that have already been fully dispatched (#359). When
// non-nil each tick checks for a bot.backlog_rocket.flip event before launching
// a goroutine, preventing redundant API calls for already-completed items.
func (p *Poller) WithBacklogRocketEvents(events *EventRecorder) *Poller {
	p.backlogRocketEvents = events
	return p
}

// WithReadyRocketDispatcher wires the Ready 🚀 reaction guide handler (#255).
// When non-nil the poller dispatches a guide-comment run for every Ready item
// so the runner can inform the user to move back to Backlog before re-applying
// the 🚀 reaction.
func (p *Poller) WithReadyRocketDispatcher(d ReadyRocketDispatcher) *Poller {
	p.readyRocketDispatcher = d
	return p
}

// WithInReviewCIDispatcher wires the In Review CI check handler (#350).
// When non-nil the poller checks CI status for each In Review PR and injects
// ci.pass when CI is failing.
func (p *Poller) WithInReviewCIDispatcher(d InReviewCIDispatcher) *Poller {
	p.inReviewCIDispatcher = d
	return p
}

// WithPRBodyChecker wires the PR body checker (#520). When non-nil the poller
// validates each In Review PR body on every reaction tick and triggers a
// worktree-local claude -p repair when the body is insufficient.
func (p *Poller) WithPRBodyChecker(d PRBodyCheckerDispatcher) *Poller {
	p.prBodyChecker = d
	return p
}

// WithSysEventRecorder wires the sysevent lifecycle recorder (#169). When non-nil
// the poller records FetchItems calls as 1-minute heartbeats in sys_events.
// WithIssueCloseHandler wires the #232 issue-close dispatch. When set,
// Poll dispatches HandleIssueClose(owner, repo, number) the first time it
// observes a given issue in state=CLOSED; idempotent for the daemon lifetime
// via an in-memory dedup set. Closed items are filtered out of the Poll
// return slice regardless of whether a handler is wired, so downstream
// dispatch (mentions, first-thing, ready-flip) cannot run for them.
func (p *Poller) WithIssueCloseHandler(h IssueCloseHandler) *Poller {
	p.closeHandler = h
	return p
}

// dispatchIssueCloseAsync is the #232 entry point. It (1) dedups against
// the per-daemon-lifetime in-memory set so a long-running CLOSED row
// doesn't re-fire every poll tick, (2) parses owner/repo, (3) launches
// HandleIssueClose in a fresh goroutine using context.Background so a
// canceled poll ctx cannot abort an in-progress destroy. Without a
// handler the dedup mark is still set so we don't enqueue work that
// would have no consumer if a handler is wired later in this process.
func (p *Poller) dispatchIssueCloseAsync(ctx context.Context, nameWithOwner string, number int) {
	owner, name, ok := splitNameWithOwner(nameWithOwner)
	if !ok {
		return
	}
	dedupKey := fmt.Sprintf("%s/%s#%d", owner, name, number)

	p.closeMu.Lock()
	if p.closeHandled == nil {
		p.closeHandled = map[string]bool{}
	}
	if p.closeHandled[dedupKey] {
		p.closeMu.Unlock()
		return
	}
	p.closeHandled[dedupKey] = true
	p.closeMu.Unlock()

	slog.InfoContext(ctx, "bot poller: dispatching issue close",
		"event", "bot.poller.issue_close_dispatch",
		"thread", dedupKey,
	)
	if p.closeHandler == nil {
		return
	}
	go p.closeHandler.HandleIssueClose(context.Background(), owner, name, number)
}

func (p *Poller) WithSysEventRecorder(r *sysevent.Recorder) *Poller {
	p.sysev = r
	return p
}

// WithDetectionRecorder wires the detection lag recorder (#313). When non-nil
// the poller records comment detections in detection_events.
func (p *Poller) WithDetectionRecorder(r *detectionevent.Recorder) *Poller {
	p.detection = r
	return p
}

// DetectionRecorderEnabled reports whether the detection lag recorder is wired (#361).
func (p *Poller) DetectionRecorderEnabled() bool { return p.detection != nil }

// WithProjectItemStore wires the bot_project_items persistence layer (#316).
// When non-nil the poller upserts fetched items to the DB on every
// successful Poll and the downstream goroutines (Run-spawned) read from
// the DB on their own ticker. Pass nil to keep the pre-#316 behaviour
// (in-memory items, FetchItems errors block dispatch).
func (p *Poller) WithProjectItemStore(s ProjectItemRepository) *Poller {
	p.projectItems = s
	return p
}

// WithContextDocSweeper wires the context doc sweeper (#328). When non-nil
// the runSplit loop spawns a dedicated goroutine that generates context docs
// for project items that do not have them yet on each fetchInterval tick.
func (p *Poller) WithContextDocSweeper(s *ContextDocSweeper) *Poller {
	p.contextDocSweeper = s
	return p
}

// Poll fetches the current Backlog, In Review, Failed, Tasks, Ready,
// Discussion, and Commands items.
//
// Per parent #12 Decision Log #2 the bot scope is limited to those statuses,
// so Poll passes all option IDs to the GraphQL layer rather than fetching
// everything and post-filtering. Ready items (#159) are dispatched for the
// Ready flip daemon. Discussion items are fetched so their observed status
// can be recorded; they also participate in the comment-polling scope so
// clarification mentions are dispatched. Commands items (#354) participate
// in comment polling only — mentions are processed but the implementation
// flow (BacklogRocket / Tasks / Ready flip) intentionally skips them so
// permanent command-board issues stay quiet outside of explicit mentions.
// Items whose content has no repo/number coordinates (DraftIssue or
// unexpected schema rows) are dropped defensively.
//
// #410 removed First thing from the scope: the `/clarify` slash command
// is invoked on demand from any status, so status-based polling is no
// longer needed.
func (p *Poller) Poll(ctx context.Context) ([]Item, error) {
	raw, err := p.fetchRawItems(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]Item, 0, len(raw))
	for _, it := range raw {
		if it.NameWithOwner == "" || it.Number == 0 {
			continue
		}
		// #232 issue close hook: dispatch DestroyAllForIssue +
		// ArchiveReviewWorktrees the first time we observe state=CLOSED for
		// a given issue, then skip emitting so downstream bot dispatch
		// (mentions / first-thing / ready-flip) never runs against a
		// closed issue. Idempotent for the daemon lifetime; the underlying
		// operations themselves are idempotent across restarts.
		if it.State == "CLOSED" {
			p.dispatchIssueCloseAsync(ctx, it.NameWithOwner, it.Number)
			continue
		}
		out = append(out, projectItemToBotItem(it))
	}
	return out, nil
}

// fetchRawItems runs the FetchItems GraphQL call with the configured
// in-scope status filter and the sysevent heartbeat. Extracted so both
// Poll and the #549 on-demand scope refresh share one fetch path and one
// filter definition.
func (p *Poller) fetchRawItems(ctx context.Context) ([]projects.Item, error) {
	filter := nonEmpty(
		config.StatusBacklog, config.StatusInReview, config.StatusFailed,
		p.cfg.GetString("status_tasks_id"), p.cfg.GetString("status_discussion_id"),
		p.cfg.GetString("status_ready_id"), p.cfg.GetString("status_command_board_id"),
	)
	sysevEnd := p.sysev.StartHeartbeat(ctx, "projects.FetchItems", sysevent.ScopeDaemon, "")
	raw, err := p.client.FetchItems(ctx, p.cfg.GetString("project_id"), filter...)
	sysevEnd(err)
	if err != nil {
		return nil, fmt.Errorf("fetch items: %w", err)
	}
	return raw, nil
}

// projectItemToBotItem converts a projects.Item into the poller's internal
// Item. Shared by Poll and the #549 on-demand refresh so both produce
// identically-shaped items.
func projectItemToBotItem(it projects.Item) Item {
	return Item{
		ProjectItemID:  it.ID,
		URL:            it.URL,
		Title:          it.Title,
		StatusOptionID: it.StatusOptionID,
		Thread: ThreadKey{
			NameWithOwner: it.NameWithOwner,
			Number:        it.Number,
		},
	}
}

// refreshScopeFromGitHub does an on-demand FRESH fetch from GitHub Projects
// (#549) and returns the in-scope items it found. It is the recovery path
// for the #316 race: a just-created Issue's @-mention can be polled by the
// comment goroutine before tickFetchItems has written the item into
// bot_project_items, so the DB-derived scope is missing it and the mention
// would be silent-dropped + the cursor advanced past it (permanent loss).
//
// Unlike Poll, this skips the #232 CLOSED-dispatch side effect — it is a
// pure read used only to re-check scope membership. CLOSED handling stays
// owned by tickFetchItems/Poll so we never double-fire DestroyAllForIssue.
//
// The freshly-fetched items are also persisted to bot_project_items so the
// next tick's DB snapshot is consistent (guarded for a nil store).
func (p *Poller) refreshScopeFromGitHub(ctx context.Context) []Item {
	raw, err := p.fetchRawItems(ctx)
	if err != nil {
		slog.WarnContext(ctx, "bot: #549 on-demand scope refresh FetchItems failed", "error", err)
		return nil
	}
	out := make([]Item, 0, len(raw))
	for _, it := range raw {
		if it.NameWithOwner == "" || it.Number == 0 || it.State == "CLOSED" {
			continue
		}
		out = append(out, projectItemToBotItem(it))
	}
	if p.projectItems != nil {
		if err := p.projectItems.Upsert(ctx, out); err != nil {
			slog.WarnContext(ctx, "bot: #549 on-demand scope refresh upsert failed", "error", err)
		}
	}
	return out
}

// refreshedScopeForTick returns the FRESH-from-GitHub scope map, fetching
// it at most once per runCommentPolling invocation (#549). Subsequent
// scope_missing comments in the same tick reuse the cached map so the extra
// GitHub cost is bounded to ≤1 FetchItems call per tick. The map is nil
// when the fetch failed or returned nothing — callers treat that as "still
// not in scope".
func (p *Poller) refreshedScopeForTick(ctx context.Context) map[ThreadKey]Item {
	if !p.refreshedScopeOnce {
		p.refreshedScopeOnce = true
		items := p.refreshScopeFromGitHub(ctx)
		if len(items) > 0 {
			p.refreshedScope, _ = buildScope(items)
		}
	}
	return p.refreshedScope
}

// Run enters the polling loop and blocks until ctx is cancelled. It
// performs an immediate poll on entry so a freshly started daemon picks up
// work without waiting a full interval.
//
// #316: when projectItems is wired the loop is split into independent
// goroutines — one fetches from GitHub and writes the DB, the rest each
// poll the DB for their own slice of statuses. A transient FetchItems
// failure therefore cannot freeze BacklogRocket dispatch (or any other
// per-status process) because each goroutine reads the DB independently.
//
// When projectItems is nil the loop falls back to the legacy single-tick
// driver so pre-#316 callers (and unit tests built around p.tick) keep
// working unchanged.
func (p *Poller) Run(ctx context.Context) error {
	interval := p.cfg.GetDuration("bot.interval")
	if interval <= 0 {
		interval = 60 * time.Second
	}
	reactionInterval := p.cfg.GetDuration("bot.reaction_interval")
	if reactionInterval <= 0 {
		reactionInterval = interval
	}
	p.initWorkerPool()
	fetchInterval := p.cfg.GetDuration("bot.fetch_interval")
	if fetchInterval <= 0 {
		fetchInterval = interval
	}
	slog.InfoContext(ctx, "bot poller started",
		"interval", interval,
		"reaction_interval", reactionInterval,
		"fetch_interval", fetchInterval,
		"project", p.cfg.GetString("project_id"),
		"max_concurrent_runs", p.workerCount,
		"projectItems_wired", p.projectItems != nil,
	)

	if p.projectItems != nil {
		p.runSplit(ctx, fetchInterval, reactionInterval)
	} else {
		p.runLegacy(ctx, interval)
	}

	// Wait for any in-flight Handle calls up to BotTimeout so we do not
	// kill in-progress claude runs mid-stream. In normal operation each
	// goroutine already waits for its launches before returning, so
	// inFlightWg is effectively 0 here; this is a safety net for edge cases.
	done := make(chan struct{})
	go func() {
		p.inFlightWg.Wait()
		close(done)
	}()
	timeout := p.botTimeout()
	select {
	case <-done:
	case <-time.After(timeout):
		slog.WarnContext(context.Background(), "bot poller: timed out waiting for in-flight handles on shutdown",
			"timeout", timeout)
	}
	// Tell mention workers to exit so the goroutines are reclaimed. We close
	// the queue only after inFlightWg drains (or the timeout fires) so we do
	// not panic on a worker still holding a work item.
	if p.workQueue != nil {
		close(p.workQueue)
		p.workerWg.Wait()
	}
	slog.InfoContext(ctx, "bot poller stopped")
	return nil
}

// runLegacy is the pre-#316 single-loop driver. Used when projectItems is
// nil (no DB persistence wired) so existing tests / callers see no change.
func (p *Poller) runLegacy(ctx context.Context, interval time.Duration) {
	if err := p.tick(ctx); err != nil {
		slog.ErrorContext(ctx, "bot poll error", "error", err)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := p.tick(ctx); err != nil {
				slog.ErrorContext(ctx, "bot poll error", "error", err)
			}
		}
	}
}

// runSplit spawns one fetch-from-GitHub goroutine and one goroutine per
// downstream process. Each downstream goroutine reads from bot_project_items
// on its own ticker so a transient FetchItems failure cannot block dispatch.
// All goroutines share *Poller fields (inFlight maps, dispatchers, worker
// pool) so the dedup invariants from #257/#300 still hold across the split.
//
// fetchInterval controls how often fetch_items hits GitHub Projects v2.
// reactionInterval controls the DB item pollers (backlog_rocket,
// ready_rocket, ready_flip, comment_polling) which only do SQLite SELECTs and
// can safely run at a shorter interval without affecting the GraphQL rate limit.
// When BotReactionInterval/BotFetchInterval are unset, Run passes the same
// value for both so the pre-#321/#320 behaviour is preserved.
func (p *Poller) runSplit(ctx context.Context, fetchInterval, reactionInterval time.Duration) {
	var wg sync.WaitGroup

	spawnFetch := func(name string, fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.runWithTicker(ctx, name, fetchInterval, fn)
		}()
	}

	spawnReaction := func(name string, fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.runWithTicker(ctx, name, reactionInterval, fn)
		}()
	}

	spawnFetch("fetch_items", p.tickFetchItems)
	spawnFetch("context_doc_sweep", p.tickContextDocSweep)
	spawnReaction("backlog_rocket", p.tickBacklogRocket)
	spawnReaction("ready_rocket", p.tickReadyRocket)
	spawnReaction("ready_flip", p.tickReadyFlip)
	spawnReaction("in_review_ci", p.tickInReviewCI)
	spawnReaction("pr_body_check", p.tickPRBodyCheck)
	spawnReaction("comment_polling", p.tickCommentPolling)

	wg.Wait()
}

// runWithTicker is the shared loop body for every #316 goroutine. It runs
// fn immediately so a fresh daemon picks up work without waiting a full
// interval, then repeats on a fixed ticker until ctx is cancelled.
func (p *Poller) runWithTicker(ctx context.Context, name string, interval time.Duration, fn func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "bot poller goroutine panicked",
				"goroutine", name, "recover", fmt.Sprintf("%v", r))
		}
	}()
	fn(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

// tickFetchItems is the GitHub item poller goroutine (#316). It calls
// FetchItems via the existing Poll path and writes the result to
// bot_project_items. A FetchItems failure is logged at warn level and the
// DB is left untouched — downstream goroutines therefore keep operating
// against the most recent successful snapshot.
func (p *Poller) tickFetchItems(ctx context.Context) {
	fetched, err := p.Poll(ctx)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: FetchItems failed; DB unchanged, downstream goroutines continue",
			"error", err)
		return
	}
	if err := p.projectItems.Upsert(ctx, fetched); err != nil {
		slog.WarnContext(ctx, "bot poll: bot_project_items upsert failed", "error", err)
		return
	}
	presentIDs := make([]string, 0, len(fetched))
	for _, it := range fetched {
		presentIDs = append(presentIDs, it.ProjectItemID)
	}
	if err := p.projectItems.MarkRemoved(ctx, presentIDs); err != nil {
		slog.WarnContext(ctx, "bot poll: bot_project_items mark-removed failed", "error", err)
	}
	slog.DebugContext(ctx, "bot poll fetched items", "count", len(fetched))
}

// tickBacklogRocket is the Backlog 🚀 dispatcher goroutine (#316). Reading
// from the DB means that even during a long FetchItems outage the rocket
// reactions on Backlog items are still picked up — the root issue (#316)
// of the original bug report.
func (p *Poller) tickBacklogRocket(ctx context.Context) {
	if p.backlogRocketDispatcher == nil {
		return
	}
	items, err := p.projectItems.SelectByStatus(ctx, config.StatusBacklog)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: backlog_rocket DB select failed", "error", err)
		return
	}
	p.processBacklogRocketItems(ctx, items)
}

// tickReadyRocket is the Ready 🚀 guide-comment goroutine (#316).
func (p *Poller) tickReadyRocket(ctx context.Context) {
	if p.readyRocketDispatcher == nil || p.cfg.GetString("status_ready_id") == "" {
		return
	}
	items, err := p.projectItems.SelectByStatus(ctx, p.cfg.GetString("status_ready_id"))
	if err != nil {
		slog.WarnContext(ctx, "bot poll: ready_rocket DB select failed", "error", err)
		return
	}
	p.processReadyRocketItems(ctx, items)
}

// tickReadyFlip is the Ready flip daemon goroutine (#316).
func (p *Poller) tickReadyFlip(ctx context.Context) {
	if p.readyFlipDispatcher == nil || p.cfg.GetString("status_ready_id") == "" {
		return
	}
	items, err := p.projectItems.SelectByStatus(ctx, p.cfg.GetString("status_ready_id"))
	if err != nil {
		slog.WarnContext(ctx, "bot poll: ready_flip DB select failed", "error", err)
		return
	}
	p.processReadyFlipItems(ctx, items)
}

// tickCommentPolling is the comment-polling goroutine (#316).
func (p *Poller) tickCommentPolling(ctx context.Context) {
	p.resetTickState()
	statuses := p.allConfiguredStatusIDs()
	items, err := p.projectItems.SelectByStatuses(ctx, statuses)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: comment_polling DB select failed", "error", err)
		return
	}
	if !p.commentPollingEnabled() {
		for _, it := range items {
			slog.DebugContext(ctx, "bot item", "thread", it.Thread.String(), "status", it.StatusOptionID, "url", it.URL)
		}
		return
	}
	p.runCommentPolling(ctx, items)
}

// tickContextDocSweep is the context-doc generation goroutine (#328). It
// reads all in-scope items from the DB and generates context docs for any
// that do not have them yet (force=false). The ContextDocSweeper's confirmed
// cache makes subsequent ticks cheap once docs are in place — only new items
// without docs incur GitHub API calls.
func (p *Poller) tickContextDocSweep(ctx context.Context) {
	if p.contextDocSweeper == nil || p.projectItems == nil {
		return
	}
	statuses := p.allConfiguredStatusIDs()
	items, err := p.projectItems.SelectByStatuses(ctx, statuses)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: context_doc_sweep DB select failed", "error", err)
		return
	}
	report := p.contextDocSweeper.Sweep(ctx, items)
	if report.Generated > 0 || report.Failed > 0 {
		slog.InfoContext(ctx, "context doc sweep done",
			"event", "bot.context_doc_sweep.done",
			"checked", report.Checked,
			"generated", report.Generated,
			"skipped", report.Skipped,
			"failed", report.Failed,
		)
	}
}

// workQueueBufferRatio is the per-worker queue capacity multiplier. The total
// channel buffer is workerCount * workQueueBufferRatio, sized so the detection
// loop can enqueue without blocking even when several long-running Claude
// handles are in flight. 64 events per worker handles realistic bursts (~hundreds
// of pending mentions) while keeping memory bounded.
const workQueueBufferRatio = 64

// workItem carries one mention event from submitHandle (detection loop) to a
// worker goroutine (execution loop). ctx is the per-tick context; tickWg counts
// down when Handle completes so the originating tick can advance the cursor
// only after all of its events have been processed.
type workItem struct {
	ctx    context.Context
	ev     MentionEvent
	tickWg *sync.WaitGroup
}

// initWorkerPool initializes the bounded queue + worker goroutines once.
// Detection (submitHandle) and execution (workerLoop) are decoupled here:
// submitHandle just enqueues; workerCount goroutines drain the queue and
// invoke sink.Handle. This means the detection loop never blocks on a busy
// worker pool — back-pressure is absorbed by the queue, and only fills when
// the buffer is exhausted (workerCount * workQueueBufferRatio events deep).
func (p *Poller) initWorkerPool() {
	if p.workQueue != nil {
		return
	}
	n := p.cfg.GetInt("bot.max_concurrent_runs")
	if n <= 0 {
		n = 3
	}
	p.workerCount = n
	p.workQueue = make(chan workItem, n*workQueueBufferRatio)
	for i := 0; i < n; i++ {
		p.workerWg.Add(1)
		go p.workerLoop()
	}
}

// workerLoop is one mention-dispatch worker. It pulls work items from the
// shared queue and runs sink.Handle synchronously, capping concurrency at
// workerCount goroutines. Exits when workQueue is closed (Poller shutdown
// after inFlightWg drains).
func (p *Poller) workerLoop() {
	defer p.workerWg.Done()
	for work := range p.workQueue {
		p.runWorkItem(work)
	}
}

// runWorkItem executes one queued mention. Extracted so the deferred
// counters fire even if sink.Handle panics.
func (p *Poller) runWorkItem(work workItem) {
	defer work.tickWg.Done()
	defer p.inFlightWg.Done()
	kind := work.ev.DetectionKind
	if kind == "" {
		kind = "issue_comment"
	}
	externalID := work.ev.DetectionExternalID
	if externalID == "" {
		externalID = fmt.Sprintf("%d", work.ev.CommentID)
	}
	p.detection.RecordStarted(work.ctx, kind, externalID)
	defer p.detection.RecordCompleted(work.ctx, kind, externalID)
	if err := p.sink.Handle(work.ctx, work.ev); err != nil {
		slog.WarnContext(work.ctx, "bot mention sink failed",
			"thread", work.ev.Thread.String(),
			"source", work.ev.Source.String(),
			"comment_id", work.ev.CommentID,
			"error", err)
	}
}

// scopeMissingGraceWindow returns the recency window within which a still-
// scope_missing Issue comment is held for retry rather than silent-dropped
// (#549). It is 2× the fetch interval so a freshly-added Issue has at least
// one full tickFetchItems cycle to land in bot_project_items before its
// mention is given up on. The fetch interval mirrors how runSplit computes
// it: bot.fetch_interval, falling back to bot.interval, falling back to 60s.
func (p *Poller) scopeMissingGraceWindow() time.Duration {
	interval := p.cfg.GetDuration("bot.fetch_interval")
	if interval <= 0 {
		interval = p.cfg.GetDuration("bot.interval")
	}
	if interval <= 0 {
		interval = 60 * time.Second
	}
	return 2 * interval
}

// botTimeout returns the per-Handle timeout used during shutdown. It reuses
// the runner's ClaudeTimeout so operators only need one knob.
func (p *Poller) botTimeout() time.Duration {
	if t := p.cfg.Runner().ClaudeTimeout; t > 0 {
		return t
	}
	return 30 * time.Minute
}

// submitHandle enqueues ev for asynchronous Handle by the worker pool. The
// enqueue is non-blocking under realistic loads (queue capacity =
// workerCount * workQueueBufferRatio); only when the buffer is exhausted does
// the caller block until a worker drains. Crucially, the detection loop is no
// longer coupled to the per-event Handle latency, so a long Claude run can no
// longer stall comment-fetching for other repositories (#408).
//
// tickWg counts events submitted by one tick. Callers MUST call tickWg.Wait()
// before advancing the cursor so a failed Handle does not lose a comment
// (at-least-once invariant from #138).
//
// Returns false without enqueueing when ctx is already cancelled so callers
// can break out of their event loops early.
func (p *Poller) submitHandle(ctx context.Context, ev MentionEvent, tickWg *sync.WaitGroup) bool {
	tickWg.Add(1)
	p.inFlightWg.Add(1)
	// #501: fire 👀 immediately — before the event enters the queue — so the
	// user sees the ACK even when all workers are busy. The goroutine races
	// against Handle's own tryReact, but GitHub's Reactions API is idempotent
	// on (user, content, comment_id) so the duplicate POST is harmless. The
	// reaction HTTP POST always completes before a response comment can arrive
	// because Handle must dequeue, tryReact, then finish a full Claude run
	// before posting — making GitHub arrival-order reversal impossible in
	// practice. Failures are swallowed (warn log only) — same policy as
	// Dispatcher.tryReact.
	if p.reactor != nil {
		r, evCopy := p.reactor, ev
		go func() {
			if err := r.AddMentionReaction(ctx, evCopy); err != nil {
				slog.WarnContext(ctx, "bot poller: pre-enqueue reaction failed",
					"thread", evCopy.Thread.String(),
					"comment_id", evCopy.CommentID,
					"error", err)
			}
		}()
	}
	select {
	case p.workQueue <- workItem{ctx: ctx, ev: ev, tickWg: tickWg}:
		return true
	case <-ctx.Done():
		tickWg.Done()
		p.inFlightWg.Done()
		return false
	}
}

// tick is the synchronous "drive every process once" entry point used by
// the legacy single-loop Run path and by every existing unit test. After
// #316 the same internal logic also feeds the dedicated DB-poller goroutines
// (see Run); tick remains so callers that already drive one tick at a time
// keep working without churn.
//
// Contract changes from pre-#316:
//   - FetchItems errors no longer propagate. They are logged at warn level
//     and the DB-backed items (or the cached lastKnownItems when no DB store
//     is wired) drive the rest of the tick. This guarantees that Backlog
//     rocket and the other per-status processes keep running through a
//     transient GraphQL outage.
//   - When projectItems is wired the items consumed by every process come
//     from bot_project_items, not the Poll response. The Poll response only
//     drives the upsert/mark-removed pair.
func (p *Poller) tick(ctx context.Context) error {
	p.resetTickState()
	fetched, pollErr := p.Poll(ctx)
	if pollErr != nil {
		slog.WarnContext(ctx, "bot poll: FetchItems failed; continuing with DB / cached items",
			"error", pollErr,
			"cached_items", len(p.lastKnownItems),
			"projectItems_wired", p.projectItems != nil)
	} else if p.projectItems != nil {
		if err := p.projectItems.Upsert(ctx, fetched); err != nil {
			slog.WarnContext(ctx, "bot poll: bot_project_items upsert failed", "error", err)
		}
		presentIDs := make([]string, 0, len(fetched))
		for _, it := range fetched {
			presentIDs = append(presentIDs, it.ProjectItemID)
		}
		if err := p.projectItems.MarkRemoved(ctx, presentIDs); err != nil {
			slog.WarnContext(ctx, "bot poll: bot_project_items mark-removed failed", "error", err)
		}
	}
	if pollErr == nil {
		p.lastKnownItems = fetched
		slog.DebugContext(ctx, "bot poll fetched items", "count", len(fetched))
	}

	// Resolve the per-process items. With projectItems wired, the DB is the
	// single source of truth for every status-driven process. Without it
	// (legacy callers / pre-#316 tests) we fall back to the in-memory items
	// from this tick's Poll (or the previous successful Poll's cache).
	items := p.itemsForTick(ctx, fetched, pollErr)

	// Dispatch Backlog 🚀 reaction handler (#206) asynchronously (#300). Each
	// item runs in its own goroutine with in-flight dedup to prevent concurrent
	// double-dispatch. Called before processReadyFlipItems so backlog goroutines
	// are launched first. #257: processing order.
	p.processBacklogRocketItems(ctx, items)

	// Dispatch Ready 🚀 guide-comment handler (#255). Posts a one-time comment
	// when an allowed user adds 🚀 on a Ready issue, guiding them to move back
	// to Backlog first.
	p.processReadyRocketItems(ctx, items)

	// Dispatch Ready flip daemon (#159) last and asynchronously (#257). Each
	// item is dispatched in its own goroutine so a long-running claude run
	// cannot block the next tick's lightweight operations.
	p.processReadyFlipItems(ctx, items)

	commentItems := items

	if !p.commentPollingEnabled() {
		for _, it := range commentItems {
			slog.DebugContext(ctx, "bot item", "thread", it.Thread.String(), "status", it.StatusOptionID, "url", it.URL)
		}
		return nil
	}

	p.runCommentPolling(ctx, commentItems)
	return nil
}

// itemsForTick returns the slice of items every per-status process should
// consume this tick. When projectItems is wired the DB is the single
// source of truth (so a transient FetchItems failure cannot starve any
// process). Otherwise the caller falls back to the in-memory cache used
// pre-#316.
func (p *Poller) itemsForTick(ctx context.Context, fetched []Item, pollErr error) []Item {
	if p.projectItems == nil {
		if pollErr != nil {
			return p.lastKnownItems
		}
		return fetched
	}
	statuses := p.allConfiguredStatusIDs()
	items, err := p.projectItems.SelectByStatuses(ctx, statuses)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: bot_project_items select failed; falling back to in-memory",
			"error", err)
		if pollErr != nil {
			return p.lastKnownItems
		}
		return fetched
	}
	return items
}

// allConfiguredStatusIDs returns the set of Project v2 status option IDs
// the poller cares about — the same set used by Poll to filter the
// FetchItems GraphQL response. Empty strings (unconfigured optional
// statuses) are pruned so the SQL IN-clause stays free of empty tokens.
func (p *Poller) allConfiguredStatusIDs() []string {
	return nonEmpty(
		config.StatusBacklog, config.StatusInReview, config.StatusFailed,
		p.cfg.GetString("status_tasks_id"), p.cfg.GetString("status_discussion_id"),
		p.cfg.GetString("status_ready_id"), p.cfg.GetString("status_command_board_id"),
	)
}

// runCommentPolling runs per-repo comment polling for the given items.
// Does nothing when items is empty or comment polling is not configured.
// tickWg tracks every Handle goroutine launched across all repos; cursor
// advances are deferred until after tickWg.Wait() to preserve the
// at-least-once delivery invariant.
func (p *Poller) runCommentPolling(ctx context.Context, items []Item) {
	if !p.commentPollingEnabled() || len(items) == 0 {
		return
	}
	p.initWorkerPool()
	scope, repos := buildScope(items)

	// Cross-repo parallelism: events from all repos are submitted before
	// waiting so goroutines from repo1 and repo2 run concurrently.
	var tickWg sync.WaitGroup
	var advances []func()

	for _, repo := range repos {
		if adv := p.pollRepo(ctx, repo, scope, &tickWg); adv != nil {
			advances = append(advances, adv)
		}
		if p.prReviewComments != nil {
			if adv := p.pollPRReviewStream(ctx, repo, scope, &tickWg); adv != nil {
				advances = append(advances, adv)
			}
		}
		if p.prReviewBodyFetcher != nil {
			if adv := p.pollPRReviewSubmissionStream(ctx, repo, scope, &tickWg); adv != nil {
				advances = append(advances, adv)
			}
		}
	}

	tickWg.Wait()
	for _, adv := range advances {
		adv()
	}
}

// processReadyFlipItems dispatches Ready flip daemon runs for each item in Ready
// status. Each Dispatch is launched in its own goroutine (#257) so a long-running
// claude run cannot block the next tick's lightweight operations. An in-flight set
// (readyFlipInFlight) prevents the same item from being dispatched a second time
// while its goroutine is still running. All goroutines are tracked via inFlightWg
// so Run() can wait for them on graceful shutdown.
func (p *Poller) processReadyFlipItems(ctx context.Context, items []Item) {
	if p.readyFlipDispatcher == nil {
		return
	}
	for _, it := range items {
		if it.StatusOptionID != p.cfg.GetString("status_ready_id") {
			continue
		}
		p.readyFlipMu.Lock()
		if p.readyFlipInFlight == nil {
			p.readyFlipInFlight = make(map[string]bool)
		}
		if p.readyFlipInFlight[it.ProjectItemID] {
			p.readyFlipMu.Unlock()
			slog.DebugContext(ctx, "bot poller: ready flip already in-flight, skipping",
				"thread", it.Thread.String(), "item", it.ProjectItemID)
			continue
		}
		p.readyFlipInFlight[it.ProjectItemID] = true
		p.readyFlipMu.Unlock()

		slog.InfoContext(ctx, "bot poller: dispatching ready flip (async)",
			"thread", it.Thread.String(), "item", it.ProjectItemID)
		item := it
		p.inFlightWg.Add(1)
		go func() {
			defer p.inFlightWg.Done()
			defer func() {
				p.readyFlipMu.Lock()
				delete(p.readyFlipInFlight, item.ProjectItemID)
				p.readyFlipMu.Unlock()
			}()
			if err := p.readyFlipDispatcher.Dispatch(context.Background(), item); err != nil {
				slog.WarnContext(context.Background(), "bot poller: ready flip dispatch failed",
					"thread", item.Thread.String(), "item", item.ProjectItemID, "error", err)
			}
		}()
	}
}

// processBacklogRocketItems dispatches the Phase 1 (#206) handler for each
// Backlog item asynchronously (#300). Each item is launched in its own goroutine
// so a slow API call for one item cannot delay the ack for another. An in-flight
// set (backlogRocketInFlight) prevents the same item from being dispatched again
// while its goroutine is still running. All goroutines are tracked via inFlightWg
// so Run() can wait for them on graceful shutdown.
func (p *Poller) processBacklogRocketItems(ctx context.Context, items []Item) {
	if p.backlogRocketDispatcher == nil {
		return
	}
	for _, it := range items {
		if it.StatusOptionID != config.StatusBacklog {
			continue
		}
		// #359: DB pre-check — skip items whose Backlog→Ready flip has already
		// been recorded in bot_events. This prevents a goroutine from being
		// launched for already-completed items across daemon restarts and on
		// every subsequent tick after a successful dispatch.
		// Exception (#533): when a bot.backlog_rocket.reset event is present,
		// a failed run cleared the marker and reaction, so re-dispatch is allowed.
		if p.backlogRocketEvents != nil {
			flipped, err := p.backlogRocketEvents.HasEventOfType(ctx, it.Thread, "bot.backlog_rocket.flip")
			if err != nil {
				slog.WarnContext(ctx, "bot poller: backlog rocket event pre-check failed — will dispatch anyway",
					"thread", it.Thread.String(), "item", it.ProjectItemID, "error", err)
			} else if flipped {
				reset, _ := p.backlogRocketEvents.HasEventOfType(ctx, it.Thread, "bot.backlog_rocket.reset")
				if !reset {
					slog.DebugContext(ctx, "bot poller: backlog rocket already dispatched (flip event in DB), skipping",
						"thread", it.Thread.String(), "item", it.ProjectItemID)
					continue
				}
				slog.DebugContext(ctx, "bot poller: backlog rocket reset event found — allowing re-dispatch",
					"thread", it.Thread.String(), "item", it.ProjectItemID)
			}
		}
		p.backlogRocketMu.Lock()
		if p.backlogRocketInFlight == nil {
			p.backlogRocketInFlight = make(map[string]bool)
		}
		if p.backlogRocketInFlight[it.ProjectItemID] {
			p.backlogRocketMu.Unlock()
			slog.DebugContext(ctx, "bot poller: backlog rocket already in-flight, skipping",
				"thread", it.Thread.String(), "item", it.ProjectItemID)
			continue
		}
		p.backlogRocketInFlight[it.ProjectItemID] = true
		p.backlogRocketMu.Unlock()

		slog.InfoContext(ctx, "bot poller: dispatching backlog rocket (async)",
			"thread", it.Thread.String(), "item", it.ProjectItemID)
		item := it
		p.inFlightWg.Add(1)
		go func() {
			defer p.inFlightWg.Done()
			defer func() {
				p.backlogRocketMu.Lock()
				delete(p.backlogRocketInFlight, item.ProjectItemID)
				p.backlogRocketMu.Unlock()
			}()
			if err := p.backlogRocketDispatcher.Dispatch(context.Background(), item); err != nil {
				slog.WarnContext(context.Background(), "bot poller: backlog rocket dispatch failed",
					"thread", item.Thread.String(), "item", item.ProjectItemID, "error", err)
			}
		}()
	}
}

// processReadyRocketItems dispatches the Ready 🚀 guide-comment handler (#255)
// for each Ready item. The runner checks for a 🚀 reaction and dedup marker
// idempotency; the poller just forwards every Ready item each tick.
// Errors are logged at warn level so one failing item does not block the rest.
func (p *Poller) processReadyRocketItems(ctx context.Context, items []Item) {
	if p.readyRocketDispatcher == nil {
		return
	}
	for _, it := range items {
		if it.StatusOptionID != p.cfg.GetString("status_ready_id") {
			continue
		}
		if err := p.readyRocketDispatcher.Dispatch(ctx, it); err != nil {
			slog.WarnContext(ctx, "bot poller: ready rocket dispatch failed",
				"thread", it.Thread.String(), "item", it.ProjectItemID, "error", err)
		}
	}
}

// tickInReviewCI is the In Review CI check goroutine (#350). It reads In Review
// items from the DB and dispatches CI checks asynchronously.
func (p *Poller) tickInReviewCI(ctx context.Context) {
	if p.inReviewCIDispatcher == nil {
		return
	}
	items, err := p.projectItems.SelectByStatus(ctx, config.StatusInReview)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: in_review_ci DB select failed", "error", err)
		return
	}
	p.processInReviewCIItems(ctx, items)
}

// processInReviewCIItems dispatches the In Review CI check handler for each
// In Review item asynchronously. An in-flight set (inReviewCIInFlight) prevents
// the same item from being dispatched again while its goroutine is still running.
// All goroutines are tracked via inFlightWg so Run() can wait for them on
// graceful shutdown.
func (p *Poller) processInReviewCIItems(ctx context.Context, items []Item) {
	if p.inReviewCIDispatcher == nil {
		return
	}
	for _, it := range items {
		if it.StatusOptionID != config.StatusInReview {
			continue
		}
		p.inReviewCIMu.Lock()
		if p.inReviewCIInFlight == nil {
			p.inReviewCIInFlight = make(map[string]bool)
		}
		if p.inReviewCIInFlight[it.ProjectItemID] {
			p.inReviewCIMu.Unlock()
			slog.DebugContext(ctx, "bot poller: in_review_ci already in-flight, skipping",
				"thread", it.Thread.String(), "item", it.ProjectItemID)
			continue
		}
		p.inReviewCIInFlight[it.ProjectItemID] = true
		p.inReviewCIMu.Unlock()

		slog.DebugContext(ctx, "bot poller: dispatching in_review_ci check (async)",
			"thread", it.Thread.String(), "item", it.ProjectItemID)
		item := it
		p.inFlightWg.Add(1)
		go func() {
			defer p.inFlightWg.Done()
			defer func() {
				p.inReviewCIMu.Lock()
				delete(p.inReviewCIInFlight, item.ProjectItemID)
				p.inReviewCIMu.Unlock()
			}()
			if err := p.inReviewCIDispatcher.Dispatch(context.Background(), item); err != nil {
				slog.WarnContext(context.Background(), "bot poller: in_review_ci dispatch failed",
					"thread", item.Thread.String(), "item", item.ProjectItemID, "error", err)
			}
		}()
	}
}

// tickPRBodyCheck is the PR body checker goroutine (#520). It reads In Review
// items from the DB and dispatches the body check asynchronously.
func (p *Poller) tickPRBodyCheck(ctx context.Context) {
	if p.prBodyChecker == nil || p.projectItems == nil {
		return
	}
	items, err := p.projectItems.SelectByStatus(ctx, config.StatusInReview)
	if err != nil {
		slog.WarnContext(ctx, "bot poll: pr_body_check DB select failed", "error", err)
		return
	}
	p.processPRBodyCheckItems(ctx, items)
}

// processPRBodyCheckItems dispatches the PR body checker for each In Review
// item asynchronously. An in-flight set prevents the same item from being
// dispatched again while its goroutine is still running.
func (p *Poller) processPRBodyCheckItems(ctx context.Context, items []Item) {
	if p.prBodyChecker == nil {
		return
	}
	for _, it := range items {
		if it.StatusOptionID != config.StatusInReview {
			continue
		}
		p.prBodyCheckerMu.Lock()
		if p.prBodyCheckerInFlight == nil {
			p.prBodyCheckerInFlight = make(map[string]bool)
		}
		if p.prBodyCheckerInFlight[it.ProjectItemID] {
			p.prBodyCheckerMu.Unlock()
			slog.DebugContext(ctx, "bot poller: pr_body_check already in-flight, skipping",
				"thread", it.Thread.String(), "item", it.ProjectItemID)
			continue
		}
		p.prBodyCheckerInFlight[it.ProjectItemID] = true
		p.prBodyCheckerMu.Unlock()

		slog.DebugContext(ctx, "bot poller: dispatching pr_body_check (async)",
			"thread", it.Thread.String(), "item", it.ProjectItemID)
		item := it
		p.inFlightWg.Add(1)
		go func() {
			defer p.inFlightWg.Done()
			defer func() {
				p.prBodyCheckerMu.Lock()
				delete(p.prBodyCheckerInFlight, item.ProjectItemID)
				p.prBodyCheckerMu.Unlock()
			}()
			if err := p.prBodyChecker.Dispatch(context.Background(), item); err != nil {
				slog.WarnContext(context.Background(), "bot poller: pr_body_check dispatch failed",
					"thread", item.Thread.String(), "item", item.ProjectItemID, "error", err)
			}
		}()
	}
}

func (p *Poller) commentPollingEnabled() bool {
	return p.repos != nil && p.comments != nil && p.sink != nil
}

// buildScope groups in-scope (Backlog / In Review / Discussion / etc.) items
// by ThreadKey and returns both a thread→Item lookup and the distinct,
// deterministic list of repositories to poll. The deterministic order keeps
// log output and test expectations stable across runs.
func buildScope(items []Item) (scope map[ThreadKey]Item, repos []string) {
	scope = make(map[ThreadKey]Item, len(items))
	seen := make(map[string]bool)
	for _, it := range items {
		if _, exists := scope[it.Thread]; !exists {
			scope[it.Thread] = it
		}
		if !seen[it.Thread.NameWithOwner] {
			seen[it.Thread.NameWithOwner] = true
			repos = append(repos, it.Thread.NameWithOwner)
		}
	}
	return scope, repos
}

// pollRepo runs one diff-poll of a single repository's /issues/comments
// stream, submits detected mention events to the worker pool, and returns
// a closure that advances the cursor. The closure must be called after
// tickWg.Wait() so the cursor is never advanced before all Handle calls
// from this tick complete — preserving the at-least-once delivery invariant.
//
// Returns nil when no cursor advance is needed (fetch error or 304 already
// handled inline).
//
// Per parent #12 the bot must be lossless about cursor advancement: a
// failed fetch leaves the persisted last_polled_at / last_etag /
// last_seen_comment_id untouched so the next tick re-attempts the same
// window.
//
// scope carries the Project v2 metadata (issue title + status option id +
// project item id) for every in-scope ThreadKey so emitted MentionEvents
// can be enriched without the dispatch path needing a second round-trip
// to either the issues endpoint or the Project. Comments whose issue
// number does not appear in scope are dropped silently — they belong to
// issues outside Backlog/In Review.
func (p *Poller) pollRepo(ctx context.Context, repo string, scope map[ThreadKey]Item, tickWg *sync.WaitGroup) func() {
	cursor, _, err := p.repos.Get(ctx, repo)
	if err != nil {
		slog.WarnContext(ctx, "bot repos get failed", "repo", repo, "error", err)
		return nil
	}
	allowedAuthors := resolveAllowedAuthors(p.cfg.GetStringSlice("bot.allowed_authors"), repoOwnerOf(repo))

	since := cursor.LastPolledAt
	// First-poll seeding: avoid scanning unbounded history. Issue #31
	// inherits the same constraint as #18 — the bot must not fetch every
	// past comment in the repo. Using time.Now() as the cursor means the
	// next tick captures only future comments, the desired Q&A semantics.
	firstPoll := since.IsZero()
	pollStartedAt := time.Now().UTC()
	if firstPoll {
		since = pollStartedAt
	}

	res, err := p.comments.FetchRepoStream(ctx, repo, since, cursor.LastETag)
	if err != nil {
		slog.WarnContext(ctx, "bot repo-stream fetch failed", "repo", repo, "error", err)
		return nil
	}
	if res.PollInterval > 0 {
		slog.DebugContext(ctx, "bot poll interval hint", "repo", repo, "x_poll_interval", res.PollInterval)
	}

	if res.NotModified {
		// 304 means nothing new across this entire repo; advance
		// last_polled_at so the next `since` window shrinks to the
		// smallest possible diff. No Handle calls are submitted so we
		// can advance the cursor immediately (no need for a closure).
		cursor.LastPolledAt = pollStartedAt
		if res.NewETag != "" {
			cursor.LastETag = res.NewETag
		}
		if err := p.repos.Upsert(ctx, cursor); err != nil {
			slog.WarnContext(ctx, "bot repos upsert failed", "repo", repo, "error", err)
		}
		return nil
	}

	// Compute the watermark over *every* comment returned, regardless of
	// whether it was in scope or matched a mention. The cursor is purely
	// a dedup guard; advancing it on out-of-scope comments is correct
	// because they cannot be re-dispatched even if the issue later moves
	// into Backlog/In Review (their ID is below the new watermark).
	maxID := cursor.LastSeenCommentID
	for _, c := range res.Comments {
		if c.ID > maxID {
			maxID = c.ID
		}
	}

	// #549 race recovery state, accumulated across this repo's comment loop:
	//   - dispatchedMaxID is the highest comment ID for which we took an
	//     action this tick (submitted a mention, posted a hint, or posted a
	//     silent-drop notice). The watermark must not be held below it.
	//   - holdID is the smallest Issue comment ID that is STILL scope_missing
	//     after a fresh GitHub re-fetch AND is recent (within the grace
	//     window). We want to retry it on a later tick by keeping the
	//     watermark below it.
	// holdID == 0 means "no comment to hold".
	dispatchedMaxID := cursor.LastSeenCommentID
	var holdID int64
	graceWindow := p.scopeMissingGraceWindow()
	now := p.nowFn()

	for _, c := range res.Comments {
		if c.ID <= cursor.LastSeenCommentID {
			continue
		}
		if c.IsBot() {
			continue
		}
		num, ok := c.IssueNumber()
		if !ok {
			continue
		}
		cID := fmt.Sprintf("%d", c.ID)
		if p.detection != nil && !c.CreatedAt.IsZero() {
			threadKey := fmt.Sprintf("%s#%d", repo, num)
			var login string
			if c.User != nil {
				login = c.User.Login
			}
			p.detection.RecordComment(ctx, threadKey, cID, c.CreatedAt, "issues.FetchComments", login)
		}
		matched, modelAlias, slashCmd, slashArgs, slashBody, legacyForm := ParseMention(c.Body, p.cfg.GetStringSlice("bot.mention_aliases"), p.cfg.BotModelAliases())
		if !matched {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "no_mention")
			// #195: hint mechanism — detect alias-recognized-but-invalid
			// mentions and post a 24h-throttled hint comment.
			var login string
			if c.User != nil {
				login = c.User.Login
			}
			if p.hintStore != nil && p.hintPoster != nil && authorAllowed(login, allowedAuthors) {
				hintThread := ThreadKey{NameWithOwner: repo, Number: num}
				if HandleMentionUnrecognized(ctx, p.hintEvents, hintThread, c, p.cfg.GetStringSlice("bot.mention_aliases"), legacyForm) {
					if posted, hErr := MaybePostHint(ctx, p.hintStore, p.hintPoster, hintThread, login, p.nowFn(), c.HTMLURL); hErr != nil {
						slog.WarnContext(ctx, "bot hint post failed", "thread", hintThread.String(), "error", hErr)
					} else if posted {
						slog.InfoContext(ctx, "bot hint comment posted", "thread", hintThread.String(), "author", login)
						// #549: a hint landed for this comment — the cursor
						// must advance past it so we don't re-post the hint.
						if c.ID > dispatchedMaxID {
							dispatchedMaxID = c.ID
						}
					}
				}
			}
			continue
		}
		var login string
		if c.User != nil {
			login = c.User.Login
		}
		// #75: silent-drop comments from authors not in the allowlist
		// before resolving the parent Issue / Project lookups. Resolving
		// first would consume rate-limit budget on attacker-driven
		// traffic and could leak side-channel timing.
		if !authorAllowed(login, allowedAuthors) {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "author_not_allowed")
			continue
		}
		// PR vs Issue: the issues/comments endpoint returns both. For
		// PR-direct mentions (#37) we resolve to the parent Issue's
		// ThreadKey so the dispatcher's state (session/worktree/lock)
		// stays keyed on the work item, while Source carries the actual
		// PR thread so the reply lands where the user is talking.
		stateThread, sourceThread, kind, item, resolveSkipReason := p.resolveTopic(ctx, repo, num, c.IsPullRequest(), SourceKindPRConversation, scope)
		// #549: the DB-derived scope can lag GitHub because tickFetchItems
		// and tickCommentPolling run on independent tickers (#316). When an
		// Issue comment is scope_missing against that snapshot, do a fresh
		// re-fetch from GitHub (lazily, ≤1 per tick) and re-resolve against
		// it. If the Issue is in scope NOW we dispatch it in this same tick
		// exactly as a non-scope_missing comment, with no silent-drop notice.
		if resolveSkipReason == "scope_missing" && !c.IsPullRequest() {
			if refreshed := p.refreshedScopeForTick(ctx); refreshed != nil {
				st2, src2, kind2, item2, skip2 := p.resolveTopic(ctx, repo, num, false, SourceKindPRConversation, refreshed)
				if skip2 == "" {
					slog.InfoContext(ctx, "bot: #549 scope recovered via fresh fetch, dispatching",
						"repo", repo, "issue_number", num, "comment_id", c.ID, "author", login)
					stateThread, sourceThread, kind, item, resolveSkipReason = st2, src2, kind2, item2, ""
				}
			}
		}
		if resolveSkipReason != "" {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, resolveSkipReason)
			// #549: hold a still-scope_missing Issue comment for retry on a
			// later tick instead of losing it, but only when it is recent
			// (within the grace window). The race this protects against is
			// transient: a just-created Issue lands in bot_project_items a
			// tick or two later, after which the held comment resolves
			// normally. Older still-missing comments are genuinely out of
			// scope, so they keep the #270 behaviour (notice + advance).
			//
			// Holding means setting the new watermark below the held
			// comment's ID, which forces every comment with a higher ID to
			// be reprocessed next tick. Reprocessing through the primary
			// dispatch path is NOT guaranteed idempotent (the IsResponded
			// gate only covers the #221 pool fallback, not Dispatcher.Handle
			// itself), so we only hold when nothing newer was acted on this
			// tick — i.e. the held comment is the newest thing we touched.
			// That is exactly the #549 race case (the mention is the latest
			// comment). When a newer comment was dispatched we fall back to
			// the #270 behaviour to avoid double-dispatching it next tick.
			recent := !c.CreatedAt.IsZero() && now.Sub(c.CreatedAt) <= graceWindow
			if resolveSkipReason == "scope_missing" && !c.IsPullRequest() && recent && c.ID > dispatchedMaxID {
				if holdID == 0 || c.ID < holdID {
					holdID = c.ID
				}
				slog.WarnContext(ctx, "bot: #549 Issue mention scope missing but recent, holding for retry",
					"repo", repo,
					"issue_number", num,
					"comment_id", c.ID,
					"cursor_was", cursor.LastSeenCommentID,
					"html_url", c.HTMLURL,
					"author", login,
				)
				// Do NOT post a silent-drop notice for a held comment — it
				// will be retried; a notice now would be premature.
				continue
			}
			// #270: surface scope-missing drops so a mention that was
			// fetched but skipped (because the parent Issue's Project
			// item is not currently in scope — typically a GraphQL
			// eventual-consistency hiccup) is greppable in operator
			// logs. For Issue comments the #549 retry above already
			// handled the recent-and-recoverable case; reaching here
			// means the comment is genuinely out of scope (or too old to
			// retry) so the cursor advances and recovery is a manual
			// re-post by the author.
			if !c.IsPullRequest() {
				slog.WarnContext(ctx, "bot: Issue mention scope missing, dropped",
					"repo", repo,
					"issue_number", num,
					"comment_id", c.ID,
					"cursor_was", cursor.LastSeenCommentID,
					"html_url", c.HTMLURL,
					"author", login,
				)
			}
			// #481: post a 24h-throttled UX notice so allow-listed authors
			// can tell their mention was seen-but-not-acted-on, instead of
			// silent confusion. The notice targets the thread the comment
			// was posted on (Issue for Issue comments, PR for PR-direct
			// mentions). authors outside BotAllowedAuthors took the early
			// `continue` above and are never notified (PR #75 rationale).
			p.maybePostSilentDropNotice(ctx, repo, num, c.IsPullRequest(), resolveSkipReason, login, c.HTMLURL)
			if c.ID > dispatchedMaxID {
				dispatchedMaxID = c.ID
			}
			continue
		}
		ev := MentionEvent{
			Thread:             stateThread,
			Source:             sourceThread,
			SourceKind:         kind,
			CommentID:          c.ID,
			AuthorLogin:        login,
			HTMLURL:            c.HTMLURL,
			Body:               c.Body,
			CreatedAt:          c.CreatedAt,
			IssueTitle:         item.Title,
			ItemStatusOptionID: item.StatusOptionID,
			ProjectItemID:      item.ProjectItemID,
			ModelAlias:         modelAlias,
			SlashCmd:           slashCmd,
			SlashArgs:          slashArgs,
			SlashBody:          slashBody,
			LegacyForm:         legacyForm,
		}
		if !p.submitHandle(ctx, ev, tickWg) {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "shutdown")
			break // ctx cancelled; remaining events will be retried next tick
		}
		if c.ID > dispatchedMaxID {
			dispatchedMaxID = c.ID
		}
	}

	// #549: when a recent Issue comment is still scope_missing after the
	// fresh fetch, hold the watermark below it so it is reprocessed next
	// tick (by which point tickFetchItems has very likely written the item
	// to bot_project_items). holdID is only set when nothing newer was
	// acted on this tick, so lowering the watermark cannot cause a
	// double-dispatch of a newer comment. Without a hold the watermark
	// advances to maxID exactly as before (#270 behaviour).
	newWatermark := maxID
	if holdID > 0 && holdID-1 < newWatermark {
		newWatermark = holdID - 1
		if newWatermark < cursor.LastSeenCommentID {
			newWatermark = cursor.LastSeenCommentID
		}
		slog.InfoContext(ctx, "bot: #549 holding cursor below scope-missing comment for retry",
			"repo", repo, "hold_comment_id", holdID, "new_watermark", newWatermark, "max_id", maxID)
	}

	// Build the cursor state now (before returning the closure) so the closure
	// captures fixed values. Repo field is preserved from the Get result.
	newCursor := RepoCursor{
		Repo:              cursor.Repo,
		LastSeenCommentID: newWatermark,
		LastPolledAt:      pollStartedAt,
		LastETag:          cursor.LastETag,
	}
	if res.NewETag != "" {
		newCursor.LastETag = res.NewETag
	}
	return func() {
		if err := p.repos.Upsert(ctx, newCursor); err != nil {
			slog.WarnContext(ctx, "bot repos upsert failed", "repo", repo, "error", err)
		}
	}
}

// pollPRReviewStream runs one diff-poll of a single repository's
// /pulls/comments stream, submits review-line mention events to the worker
// pool, and returns a closure that advances the cursor. Like pollRepo the
// closure must be called after tickWg.Wait().
//
// The cursor lives in bot_repos under the namespaced key "<repo>#pulls"
// so it does not collide with the /issues/comments cursor for the same
// repo. The two streams advance independently; the only shared state is
// the per-tick prParentCache.
func (p *Poller) pollPRReviewStream(ctx context.Context, repo string, scope map[ThreadKey]Item, tickWg *sync.WaitGroup) func() {
	cursorKey := repo + "#pulls"
	cursor, _, err := p.repos.Get(ctx, cursorKey)
	if err != nil {
		slog.WarnContext(ctx, "bot pulls-stream repos get failed", "repo", repo, "error", err)
		return nil
	}
	allowedAuthors := resolveAllowedAuthors(p.cfg.GetStringSlice("bot.allowed_authors"), repoOwnerOf(repo))

	since := cursor.LastPolledAt
	firstPoll := since.IsZero()
	pollStartedAt := time.Now().UTC()
	if firstPoll {
		since = pollStartedAt
	}

	res, err := p.prReviewComments.FetchPRReviewStream(ctx, repo, since, cursor.LastETag)
	if err != nil {
		slog.WarnContext(ctx, "bot pulls-stream fetch failed", "repo", repo, "error", err)
		return nil
	}
	if res.PollInterval > 0 {
		slog.DebugContext(ctx, "bot pulls-stream poll interval hint", "repo", repo, "x_poll_interval", res.PollInterval)
	}

	if res.NotModified {
		// Advance cursor immediately — no Handle calls submitted.
		notModCursor := RepoCursor{
			Repo:              cursorKey,
			LastSeenCommentID: cursor.LastSeenCommentID,
			LastPolledAt:      pollStartedAt,
			LastETag:          cursor.LastETag,
		}
		if res.NewETag != "" {
			notModCursor.LastETag = res.NewETag
		}
		if err := p.repos.Upsert(ctx, notModCursor); err != nil {
			slog.WarnContext(ctx, "bot pulls-stream repos upsert failed", "repo", repo, "error", err)
		}
		return nil
	}

	maxID := cursor.LastSeenCommentID
	for i := range res.Comments {
		if id := res.Comments[i].ID; id > maxID {
			maxID = id
		}
	}

	for i := range res.Comments {
		c := &res.Comments[i]
		if c.ID <= cursor.LastSeenCommentID {
			continue
		}
		if c.IsBot() {
			continue
		}
		num, ok := c.PRNumber()
		if !ok {
			continue
		}
		cID := fmt.Sprintf("%d", c.ID)
		if p.detection != nil && !c.CreatedAt.IsZero() {
			threadKey := fmt.Sprintf("%s#%d", repo, num)
			var login string
			if c.User != nil {
				login = c.User.Login
			}
			p.detection.RecordComment(ctx, threadKey, cID, c.CreatedAt, "pullsComments.FetchPRReviewStream", login)
		}
		matched, modelAlias, slashCmd, slashArgs, slashBody, legacyForm := ParseMention(c.Body, p.cfg.GetStringSlice("bot.mention_aliases"), p.cfg.BotModelAliases())
		if !matched {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "no_mention")
			continue
		}
		_ = legacyForm // PR review-line mentions don't trigger hint posting
		var login string
		if c.User != nil {
			login = c.User.Login
		}
		// #75: silent-drop authors outside the allowlist before parent-
		// Issue resolution so attacker-driven traffic does not consume
		// the GraphQL rate limit budget.
		if !authorAllowed(login, allowedAuthors) {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "author_not_allowed")
			continue
		}
		// A review-line comment is always on a PR by construction, so
		// resolveTopic always takes the PR branch. SourceKind is set to
		// PR review-line so the prompt builder renders the diff-anchor
		// block and the dispatcher posts the reply via the /pulls/comments
		// endpoint instead of /issues/comments.
		stateThread, sourceThread, kind, item, resolveSkipReason := p.resolveTopic(ctx, repo, num, true, SourceKindPRReviewLine, scope)
		if resolveSkipReason != "" {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, resolveSkipReason)
			// #481: notify the PR conversation (not the review-line thread)
			// so the dropped author sees a single, throttled explanation
			// even when multiple review-line mentions hit the same PR. The
			// author_not_allowed branch above already `continue`d so only
			// allow-listed authors reach this site.
			p.maybePostSilentDropNotice(ctx, repo, num, true, resolveSkipReason, login, c.HTMLURL)
			continue
		}
		ev := MentionEvent{
			Thread:      stateThread,
			Source:      sourceThread,
			SourceKind:  kind,
			CommentID:   c.ID,
			AuthorLogin: login,
			HTMLURL:     c.HTMLURL,
			Body:        c.Body,
			CreatedAt:   c.CreatedAt,
			ReviewContext: ReviewLineContext{
				Path:        c.Path,
				Line:        c.ResolvedLine(),
				DiffHunk:    c.DiffHunk,
				InReplyToID: c.InReplyToID,
			},
			IssueTitle:         item.Title,
			ItemStatusOptionID: item.StatusOptionID,
			ProjectItemID:      item.ProjectItemID,
			ModelAlias:         modelAlias,
			SlashCmd:           slashCmd,
			SlashArgs:          slashArgs,
			SlashBody:          slashBody,
		}
		if !p.submitHandle(ctx, ev, tickWg) {
			p.detection.RecordSkipReason(ctx, "issue_comment", cID, "shutdown")
			break // ctx cancelled
		}
	}

	newCursor := RepoCursor{
		Repo:              cursorKey,
		LastSeenCommentID: maxID,
		LastPolledAt:      pollStartedAt,
		LastETag:          cursor.LastETag,
	}
	if res.NewETag != "" {
		newCursor.LastETag = res.NewETag
	}
	return func() {
		if err := p.repos.Upsert(ctx, newCursor); err != nil {
			slog.WarnContext(ctx, "bot pulls-stream repos upsert failed", "repo", repo, "error", err)
		}
	}
}

// pollPRReviewSubmissionStream fetches review submission bodies for every PR
// in scope within repo via /repos/{o}/{r}/pulls/{n}/reviews, submits
// detected mention events to the worker pool, and returns a closure that
// advances the cursor. Like pollRepo and pollPRReviewStream the closure must
// be called after tickWg.Wait().
//
// The cursor lives in bot_repos under the namespaced key "<repo>#reviews" so
// it does not collide with the /issues/comments or /pulls/comments cursors.
// LastSeenCommentID stores the maximum review ID seen across all in-scope PRs
// (review IDs are monotonically increasing globally like comment IDs).
//
// Unlike the other two streams, /pulls/{n}/reviews does not support ETag
// conditional GETs or `since` filtering. The poller relies on ID-based dedup
// and first-poll seeding (skipping dispatch when LastPolledAt is zero so
// historical reviews on a fresh install do not flood the sink).
//
// Only reviews in state APPROVED, CHANGES_REQUESTED, COMMENTED, or DISMISSED
// are dispatched. PENDING reviews (unsubmitted drafts) are silently skipped
// to avoid acting on content the author has not yet published (#137 決定 B).
//
// Empty bodies are automatically rejected by ParseMention so no explicit
// check is needed (#137 論点 4).
func (p *Poller) pollPRReviewSubmissionStream(ctx context.Context, repo string, scope map[ThreadKey]Item, tickWg *sync.WaitGroup) func() {
	cursorKey := repo + "#reviews"
	cursor, found, err := p.repos.Get(ctx, cursorKey)
	if err != nil {
		slog.WarnContext(ctx, "bot reviews-stream repos get failed", "repo", repo, "error", err)
		return nil
	}
	allowedAuthors := resolveAllowedAuthors(p.cfg.GetStringSlice("bot.allowed_authors"), repoOwnerOf(repo))

	firstPoll := !found || cursor.LastPolledAt.IsZero()
	pollStartedAt := time.Now().UTC()

	prNumbers := collectPRNumbersFromScope(ctx, p.issuePRLister, repo, scope)
	if len(prNumbers) == 0 && !firstPoll {
		// Nothing in scope; no cursor advance needed.
		return nil
	}

	maxID := cursor.LastSeenCommentID
	dispatched := false

	for _, prNumber := range prNumbers {
		res, err := p.prReviewBodyFetcher.FetchPRReviews(ctx, repo, prNumber)
		if err != nil {
			slog.WarnContext(ctx, "bot reviews-stream fetch failed",
				"repo", repo, "pr_number", prNumber, "error", err)
			continue
		}

		for i := range res.Reviews {
			if id := res.Reviews[i].ID; id > maxID {
				maxID = id
			}
		}

		if firstPoll {
			// Seed only — do not dispatch historical reviews.
			continue
		}

		for i := range res.Reviews {
			r := &res.Reviews[i]
			if r.ID <= cursor.LastSeenCommentID {
				continue
			}
			if r.IsBot() {
				continue
			}
			if r.IsPending() {
				slog.DebugContext(ctx, "bot reviews-stream: skipping PENDING review",
					"repo", repo, "pr_number", prNumber, "review_id", r.ID)
				continue
			}
			rID := fmt.Sprintf("%d", r.ID)
			if p.detection != nil && !r.SubmittedAt.IsZero() {
				threadKey := fmt.Sprintf("%s#%d", repo, prNumber)
				var login string
				if r.User != nil {
					login = r.User.Login
				}
				p.detection.RecordComment(ctx, threadKey, rID, r.SubmittedAt, "pulls.FetchPRReviews", login)
			}
			matched, modelAlias, slashCmd, slashArgs, slashBody, _ := ParseMention(r.Body, p.cfg.GetStringSlice("bot.mention_aliases"), p.cfg.BotModelAliases())
			if !matched {
				p.detection.RecordSkipReason(ctx, "issue_comment", rID, "no_mention")
				continue
			}
			var login string
			if r.User != nil {
				login = r.User.Login
			}
			if !authorAllowed(login, allowedAuthors) {
				p.detection.RecordSkipReason(ctx, "issue_comment", rID, "author_not_allowed")
				continue
			}
			stateThread, sourceThread, kind, item, resolveSkipReason := p.resolveTopic(ctx, repo, prNumber, true, SourceKindPRReviewBody, scope)
			if resolveSkipReason != "" {
				p.detection.RecordSkipReason(ctx, "issue_comment", rID, resolveSkipReason)
				// #481: same throttled notice for review-submission mentions.
				p.maybePostSilentDropNotice(ctx, repo, prNumber, true, resolveSkipReason, login, r.HTMLURL)
				continue
			}
			ev := MentionEvent{
				Thread:             stateThread,
				Source:             sourceThread,
				SourceKind:         kind,
				CommentID:          r.ID,
				AuthorLogin:        login,
				HTMLURL:            r.HTMLURL,
				Body:               r.Body,
				CreatedAt:          r.SubmittedAt,
				IssueTitle:         item.Title,
				ItemStatusOptionID: item.StatusOptionID,
				ProjectItemID:      item.ProjectItemID,
				ModelAlias:         modelAlias,
				SlashCmd:           slashCmd,
				SlashArgs:          slashArgs,
				SlashBody:          slashBody,
			}
			dispatched = true
			if !p.submitHandle(ctx, ev, tickWg) {
				p.detection.RecordSkipReason(ctx, "issue_comment", rID, "shutdown")
				// ctx cancelled; build cursor with what we have and return.
				goto buildCursor
			}
		}
	}

buildCursor:
	_ = dispatched
	newCursor := RepoCursor{
		Repo:              cursorKey,
		LastSeenCommentID: maxID,
		LastPolledAt:      pollStartedAt,
	}
	return func() {
		if err := p.repos.Upsert(ctx, newCursor); err != nil {
			slog.WarnContext(ctx, "bot reviews-stream repos upsert failed", "repo", repo, "error", err)
		}
	}
}

// resolveTopic maps an issue/PR comment to the (Thread, Source) pair the
// dispatcher needs. For an Issue comment the two are identical; for a PR
// comment Thread is the parent Issue's ThreadKey and Source is the PR.
// Returns ok=false when the comment cannot be routed (parent Issue not in
// scope, external PR with no detectable parent, etc.) and the caller
// silent-skips per #37 ① (外部 PR).
//
// When ok=false, skipReason holds the detection-log skip_reason value (#449):
//   - "scope_missing"              — Issue comment whose parent is not in scope
//   - "external_pr_parent_unknown" — PR comment with no resolvable parent Issue
//   - "scope_missing_pr"           — PR comment whose parent Issue is not in scope
//
// prKind controls whether SourceKind is PR conversation or PR
// review-line; pass SourceKindPRConversation/SourceKindPRReviewLine
// explicitly so the same helper drives both polling paths. For Issue
// comments prKind is ignored and SourceKindIssueConversation is used.
func (p *Poller) resolveTopic(ctx context.Context, repo string, num int, isPR bool, prKind SourceKind, scope map[ThreadKey]Item) (stateThread, sourceThread ThreadKey, kind SourceKind, item Item, skipReason string) {
	if !isPR {
		// Issue comment: Thread == Source, the scope map's own key works.
		thread := ThreadKey{NameWithOwner: repo, Number: num}
		it, inScope := scope[thread]
		if !inScope {
			return ThreadKey{}, ThreadKey{}, "", Item{}, "scope_missing"
		}
		return thread, thread, SourceKindIssueConversation, it, ""
	}

	// PR comment: resolve the parent Issue, then look up its scope entry.
	parent, found := p.lookupPRParent(ctx, repo, num)
	if !found {
		// External PR (#37 ① 外部 PR): no `feat/issue-<N>-...` branch
		// and no `closingIssuesReferences`. Silent skip with a warn so
		// operators can spot misconfigured PRs in logs.
		slog.WarnContext(ctx, "bot: PR mention has no resolvable parent Issue, skipping",
			"repo", repo, "pr_number", num)
		return ThreadKey{}, ThreadKey{}, "", Item{}, "external_pr_parent_unknown"
	}
	parentThread := ThreadKey{NameWithOwner: repo, Number: parent}
	prThread := ThreadKey{NameWithOwner: repo, Number: num}
	it, inScope := scope[parentThread]
	if !inScope {
		// Parent Issue is not in Backlog/InReview scope (or not in this
		// Project). Per #37 論点 14 the PR mention is silently ignored —
		// the bot only acts when the parent Issue is actively being worked.
		// #270 A決定: upgraded to WarnContext so internal PRs whose
		// parent Issue is transiently missing from scope (GraphQL
		// eventual-consistency hiccup) are greppable in operator logs.
		slog.WarnContext(ctx, "bot: PR mention parent Issue not in scope, skipping",
			"repo", repo, "pr_number", num, "parent_issue", parent)
		return ThreadKey{}, ThreadKey{}, "", Item{}, "scope_missing_pr"
	}
	return parentThread, prThread, prKind, it, ""
}

// lookupPRParent returns the parent Issue number for a PR, using a
// per-tick memo cache so the same PR queried by both the
// /issues/comments and /pulls/comments streams within a single tick only
// costs one GraphQL round-trip. The cache is reset at the start of each
// tick by resetTickState.
func (p *Poller) lookupPRParent(ctx context.Context, repo string, prNumber int) (int, bool) {
	if p.prResolver == nil {
		return 0, false
	}
	cacheKey := fmt.Sprintf("%s#%d", repo, prNumber)
	if cached, ok := p.prParentCache[cacheKey]; ok {
		if cached == 0 {
			return 0, false
		}
		return cached, true
	}
	owner, name, ok := splitNameWithOwner(repo)
	if !ok {
		return 0, false
	}
	parent, method, err := p.prResolver.ResolveParentIssue(ctx, owner, name, prNumber)
	if err != nil {
		slog.WarnContext(ctx, "bot: PR parent resolve failed", "repo", repo, "pr_number", prNumber, "error", err)
		// Negative cache: don't retry the same PR within the same tick
		// — the upstream is probably hiccuping and we'll get fresh
		// chances every subsequent tick.
		p.prParentCache[cacheKey] = 0
		return 0, false
	}
	if parent <= 0 {
		p.prParentCache[cacheKey] = 0
		return 0, false
	}
	slog.DebugContext(ctx, "bot: PR parent resolved", "repo", repo, "pr_number", prNumber, "parent_issue", parent, "method", method)
	p.prParentCache[cacheKey] = parent
	return parent, true
}

// maybePostSilentDropNotice posts a one-line UX explanation comment when a
// mention was silent-dropped on a resolve failure (#481). When the store /
// poster pair is unwired the call is a no-op so legacy callers (and tests
// that don't care about the UX path) keep working. Reasons that don't have
// a body template (e.g. unrelated skip reasons) silently no-op via the
// helper itself. The thread used as the notice target is the Issue itself
// for Issue comments and the PR conversation for any PR-side comment.
func (p *Poller) maybePostSilentDropNotice(ctx context.Context, repo string, num int, isPR bool, resolveSkipReason, login, replyToURL string) {
	if p.silentDropStore == nil || p.silentDropPoster == nil {
		return
	}
	thread := ThreadKey{NameWithOwner: repo, Number: num}
	posted, err := MaybePostSilentDropNotice(ctx, p.silentDropStore, p.silentDropPoster, thread, SilentDropReason(resolveSkipReason), login, p.nowFn(), replyToURL)
	if err != nil {
		slog.WarnContext(ctx, "bot silent-drop notice post failed",
			"thread", thread.String(), "reason", resolveSkipReason, "is_pr", isPR, "error", err)
		return
	}
	if posted {
		slog.InfoContext(ctx, "bot silent-drop notice posted",
			"thread", thread.String(), "reason", resolveSkipReason, "is_pr", isPR, "author", login)
	}
}

// splitNameWithOwner splits "owner/repo" into its two halves. Returns
// ok=false when the input is malformed.
func splitNameWithOwner(nwo string) (owner, name string, ok bool) {
	for i := 0; i < len(nwo); i++ {
		if nwo[i] == '/' {
			return nwo[:i], nwo[i+1:], i > 0 && i < len(nwo)-1
		}
	}
	return "", "", false
}

// resetTickState clears the per-tick caches. Called at the top of every
// tick so a parent-Issue lookup that succeeded on one tick can be
// re-verified on the next (in case the underlying PR's branch or
// closingIssuesReferences changed).
func (p *Poller) resetTickState() {
	p.prParentCache = make(map[string]int)
	// #549: drop the previous tick's fresh-scope cache so the on-demand
	// re-fetch happens at most once per tick and reflects the latest
	// Projects state.
	p.refreshedScopeOnce = false
	p.refreshedScope = nil
}

// Start launches the bot poller in a goroutine when cfg.GetBool("bot.enabled") is true.
// Returns (true, done) when started, where done is closed once Run exits;
// returns (false, nil) when the bot is disabled, leaving the existing
// Projects-driven flow untouched.
//
// Daemons should select on done to detect early bot termination so log
// signals are not lost.
func Start(ctx context.Context, client ProjectClient, cfg *config.Config) (started bool, done <-chan struct{}) {
	return StartWithComments(ctx, client, cfg, nil, nil, nil)
}

// StartWithComments is the comment-aware variant of Start. When repos,
// comments, and sink are all non-nil, the launched poller polls each
// in-scope repository's /issues/comments stream and forwards detected
// mentions to sink. When any of them is nil the poller falls back to
// items-only mode.
func StartWithComments(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink) (started bool, done <-chan struct{}) {
	return StartWithCommentsAndPR(ctx, client, cfg, repos, comments, sink, nil, nil)
}

// StartWithCommentsAndPR is the PR-direct-mention-aware variant of
// StartWithComments. resolver maps a PR number to its parent Issue;
// reviewComments enables the /pulls/comments stream for review-line
// mentions. Pass nil for either to disable that half — the conversation
// path still works on its own, and the review-line path can run without
// a resolver if all comments come from already-cached PRs (rare in
// practice). When both are nil the poller behaves exactly like
// StartWithComments.
func StartWithCommentsAndPR(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink, resolver PRResolver, reviewComments PRReviewCommenter) (started bool, done <-chan struct{}) {
	return StartFull(ctx, client, cfg, repos, comments, sink, resolver, reviewComments)
}

// StartFull is the full-featured variant of StartWithCommentsAndPR. The
// First thing dispatcher parameter was removed in #410 — clarify is now
// driven by the `/clarify` slash command instead of a status trigger.
func StartFull(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink, resolver PRResolver, reviewComments PRReviewCommenter) (started bool, done <-chan struct{}) {
	return StartWithPRReviewBody(ctx, client, cfg, repos, comments, sink, resolver, reviewComments, nil)
}

// StartWithPRReviewBody is the full-featured variant of StartFull that also
// wires the /pulls/{n}/reviews polling path (#137). When reviewBodyFetcher is
// non-nil the poller detects @-mentions in PR review submission bodies and
// dispatches them as SourceKindPRReviewBody events. Pass nil to keep the
// pre-#137 behaviour.
func StartWithPRReviewBody(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink, resolver PRResolver, reviewComments PRReviewCommenter, reviewBodyFetcher PRReviewBodyFetcher) (started bool, done <-chan struct{}) {
	return StartWithPRReviewBodyAndReadyFlip(ctx, client, cfg, repos, comments, sink, resolver, reviewComments, reviewBodyFetcher, nil, nil, nil, nil, nil)
}

// StartWithPRReviewBodyAndReadyFlip is the full-featured variant of StartWithPRReviewBody
// (pre-#328, no context-doc sweeper). Use StartWithProjectItems directly to wire the sweeper.
// that also wires the Ready flip daemon dispatcher (#159), Backlog 🚀 reaction
// dispatcher (#206), Ready 🚀 guide-comment dispatcher (#255), sysevent recorder,
// and #232 issue-close handler. Pass nil to disable any of them.
func StartWithPRReviewBodyAndReadyFlip(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink, resolver PRResolver, reviewComments PRReviewCommenter, reviewBodyFetcher PRReviewBodyFetcher, readyFlipDispatcher ReadyFlipDispatcher, backlogRocketDispatcher BacklogRocketDispatcher, readyRocketDispatcher ReadyRocketDispatcher, sysevRec *sysevent.Recorder, closeHandler IssueCloseHandler) (started bool, done <-chan struct{}) {
	return StartWithProjectItems(ctx, client, cfg, repos, comments, sink, resolver, reviewComments, reviewBodyFetcher, readyFlipDispatcher, backlogRocketDispatcher, readyRocketDispatcher, sysevRec, closeHandler, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
}

// StartWithProjectItems is the #316 variant that also wires the
// bot_project_items persistence layer. When projectItems is non-nil the
// poller splits its loop into independent goroutines so a transient
// FetchItems failure no longer freezes per-status dispatch (BacklogRocket
// etc). Pass nil to keep the pre-#316 behaviour.
//
// issuePRLister (#311): when non-nil the review-submission poller resolves
// in-scope Issue threads to their linked PRs via bot_issue_prs so @-mentions
// in PR review bodies are dispatched even when the PR is not registered as a
// Project item. Pass nil to keep the pre-#311 behaviour.
//
// sweeper (#328): when non-nil the poller also runs a context-doc generation
// goroutine on each fetchInterval tick, generating docs for items that do not
// have them yet. Pass nil to disable the sweep.
//
// backlogRocketEvents (#359): when non-nil processBacklogRocketItems uses it
// to pre-check the bot_events DB for a bot.backlog_rocket.flip record before
// launching a goroutine for each Backlog item, skipping already-dispatched ones.
//
// detectionRec (#361): when non-nil the poller records comment/reaction
// detection events into detection_events. Pass nil to disable recording.
//
// inReviewCIDispatcher (#350): when non-nil the poller checks CI status for
// each In Review PR and injects ci.pass when CI is failing.
//
// #410 removed the FirstThingDispatcher parameter from this signature: the
// clarify flow is now invoked via the `/clarify` slash command and no longer
// needs a status-driven dispatch path.
//
// #481 added silentDropStore / silentDropPoster: when both are non-nil the
// poller posts a 24h-throttled UX notice on silent-drop sites so allow-
// listed authors learn their mention was seen-but-not-acted-on. Pass nil to
// keep the legacy silent behaviour.
//
// #501 added reactor: when non-nil submitHandle fires AddMentionReaction
// before enqueueing so users see 👀 immediately even when all workers are busy.
// Pass nil to disable (legacy behaviour — reaction only fires inside Handle).
func StartWithProjectItems(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink, resolver PRResolver, reviewComments PRReviewCommenter, reviewBodyFetcher PRReviewBodyFetcher, readyFlipDispatcher ReadyFlipDispatcher, backlogRocketDispatcher BacklogRocketDispatcher, readyRocketDispatcher ReadyRocketDispatcher, sysevRec *sysevent.Recorder, closeHandler IssueCloseHandler, issuePRLister IssuePRLister, projectItems ProjectItemRepository, sweeper *ContextDocSweeper, backlogRocketEvents *EventRecorder, detectionRec *detectionevent.Recorder, inReviewCIDispatcher InReviewCIDispatcher, silentDropStore SilentDropNoticeStore, silentDropPoster CommentPoster, reactor MentionReactor, prBodyChecker PRBodyCheckerDispatcher) (started bool, done <-chan struct{}) {
	if !cfg.GetBool("bot.enabled") {
		return false, nil
	}
	p := NewPoller(client, cfg)
	if sysevRec != nil {
		p.WithSysEventRecorder(sysevRec)
	}
	if detectionRec != nil {
		p.WithDetectionRecorder(detectionRec)
	}
	if repos != nil && comments != nil {
		p.WithCommentPolling(repos, comments, sink)
	}
	if resolver != nil || reviewComments != nil {
		p.WithPRDirectMentions(resolver, reviewComments)
	}
	if reviewBodyFetcher != nil {
		p.WithPRReviewBodyMentions(reviewBodyFetcher)
	}
	if issuePRLister != nil {
		p.WithIssuePRLookup(issuePRLister)
	}
	if readyFlipDispatcher != nil {
		p.WithReadyFlipDispatcher(readyFlipDispatcher)
	}
	if backlogRocketDispatcher != nil {
		p.WithBacklogRocketDispatcher(backlogRocketDispatcher)
	}
	if readyRocketDispatcher != nil {
		p.WithReadyRocketDispatcher(readyRocketDispatcher)
	}
	if closeHandler != nil {
		p.WithIssueCloseHandler(closeHandler)
	}
	if projectItems != nil {
		p.WithProjectItemStore(projectItems)
	}
	if sweeper != nil {
		p.WithContextDocSweeper(sweeper)
	}
	if backlogRocketEvents != nil {
		p.WithBacklogRocketEvents(backlogRocketEvents)
	}
	if inReviewCIDispatcher != nil {
		p.WithInReviewCIDispatcher(inReviewCIDispatcher)
	}
	if prBodyChecker != nil {
		p.WithPRBodyChecker(prBodyChecker)
	}
	if silentDropStore != nil && silentDropPoster != nil {
		p.WithSilentDropNotice(silentDropStore, silentDropPoster)
	}
	if reactor != nil {
		p.WithReactor(reactor)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = p.Run(ctx)
	}()
	return true, exited
}

// nonEmpty returns only the non-empty strings from vals. Used to build the
// FetchItems filter so unconfigured optional status IDs don't pollute the query.
func nonEmpty(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
