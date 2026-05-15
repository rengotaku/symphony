package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner"
)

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
type WorktreeResolver interface {
	Resolve(ctx context.Context, key ThreadKey, status string) (string, error)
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
// feedback before (and, on cooldown skip, instead of) the bot's reply.
//
//   - AddMentionReaction: 👀 on PR mentions — "拾われた / 処理中" before the
//     Q&A reply lands (#46). Issue threads get Project Status feedback so
//     the implementation skips them.
//   - AddCooldownReaction: 😕 when a mention is silently dropped because
//     of the per-thread cooldown (#87). Without this the user sees no
//     feedback at all on rapid re-mentions ("did the bot even see me?").
//     Fires on every comment surface; the silent-drop applies everywhere.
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

// ProjectStatusUpdater toggles a Project v2 item's Status field. The
// dispatcher calls this once at run start (→ Processing) and once at run
// end (→ original status) so #29's exclusive lock holds even when the
// Q&A run panics or times out.
type ProjectStatusUpdater interface {
	UpdateStatus(ctx context.Context, projectID, itemID, fieldID, optionID string) error
}

// Dispatcher wires the Q&A pipeline. It implements MentionSink so the
// existing comment poller can plug it in unchanged.
//
// On every mention it:
//  1. Transitions the Project item to Processing (#29) so concurrent
//     mentions on the same thread are excluded.
//  2. Resolves the per-thread session_id (new on first call, resume after).
//  3. Resolves the per-thread worktree path (new for Backlog, the symphony
//     PR worktree for In Review).
//  4. Loads the issue body + recent comments.
//  5. Renders the prompt and runs claude in the sandbox.
//  6. Posts the assistant reply to the thread; on any failure posts a
//     fallback warning so the user is not left waiting silently.
//  7. Restores the Project item's original Status (success or failure).
type Dispatcher struct {
	sessions      SessionResolver
	worktrees     WorktreeResolver
	runner        ClaudeRunner
	poster        CommentPoster
	reactor       MentionReactor
	guard         GuardStore
	throttles     map[QuotaMode]Throttle
	costCaps      map[QuotaMode]CostCap
	projectStatus ProjectStatusUpdater
	projectID     string
	statusFieldID string
	statusProcID  string
	botName       string
	now           func() time.Time
}

// DispatcherDeps groups the dispatcher's external dependencies. Each is
// required; pass nil only in tests that exercise validation directly.
//
// Guard / Throttle / CostCap are added by #21 to enforce per-thread rate
// limits and token caps. Guard may be nil in tests that intentionally
// exercise the legacy unguarded path; production wiring (cmd/daemon.go)
// always supplies all three.
//
// ProjectStatus / ProjectID / StatusFieldID / ProjectStatusProcessing are
// added by #29 for the Processing exclusive lock. ProjectStatus may be nil
// in tests that pre-date #29; when nil the dispatcher skips the transition
// and behaves as before.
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
	// Throttle / CostCap supply mode-agnostic caps applied to every mode.
	// They are kept for back-compat with pre-#60 callers; pass per-mode
	// overrides via Throttles / CostCaps which take precedence on the
	// modes they cover.
	Throttle                Throttle
	CostCap                 CostCap
	Throttles               map[QuotaMode]Throttle
	CostCaps                map[QuotaMode]CostCap
	ProjectStatus           ProjectStatusUpdater
	ProjectID               string
	StatusFieldID           string
	ProjectStatusProcessing string
	BotName                 string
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
		sessions:      deps.Sessions,
		worktrees:     deps.Worktrees,
		runner:        deps.Runner,
		poster:        deps.Poster,
		reactor:       deps.Reactor,
		guard:         deps.Guard,
		throttles:     throttles,
		costCaps:      costCaps,
		projectStatus: deps.ProjectStatus,
		projectID:     deps.ProjectID,
		statusFieldID: deps.StatusFieldID,
		statusProcID:  deps.ProjectStatusProcessing,
		botName:       deps.BotName,
		now:           time.Now,
	}
}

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

	// Processing is a transient lock state, not a mode-bearing state. An
	// event arriving with Status==Processing means another dispatch run
	// (this process or a peer) is already executing on this item. Skip
	// silently rather than racing — the next polling tick will pick the
	// mention up if appropriate. This pre-empts mode resolution because
	// Processing does not map to Issue Ops or PR Ops.
	if d.statusProcID != "" && ev.ItemStatusOptionID == d.statusProcID {
		slog.InfoContext(ctx, "bot dispatch: skipped (already Processing)",
			"thread", ev.Thread.String(), "comment_id", ev.CommentID)
		return nil
	}

	// #78: slash-command early-route. `/codereset` is a host-side worktree
	// reset — it does NOT spawn a sandbox or call claude (やってはいけ
	// ないこと #1) and it does NOT participate in guard / cost-cap /
	// session machinery (DoD: 回数制限なし). Route before the Q&A
	// pipeline so codereset stays a pure side effect.
	if ev.Command == "codereset" {
		return d.handleCodereset(ctx, ev)
	}

	// #77: mode/role dispatch is gone — Streaming (vs simple wall-clock)
	// is the only operational distinction we still need from Project v2
	// Status. In Review (PR Ops) workloads run long Edit / Bash / `make
	// ci` loops, so they need the streaming watchdog; Backlog (Issue Ops)
	// and Q&A are short reads, so the simple path is enough.
	quotaMode, quotaErr := quotaModeFromStatus(ev.ItemStatusOptionID)
	if quotaErr != nil {
		d.postFallback(ctx, ev, "status resolve", quotaErr)
		return fmt.Errorf("status resolve %s: %w", ev.Thread.String(), quotaErr)
	}
	streaming := ev.ItemStatusOptionID == config.StatusInReview
	state, gateOK, throttleDecision, err := d.checkGuards(ctx, ev, quotaMode)
	if err != nil {
		return err
	}
	if !gateOK {
		return nil
	}

	// #29: take the Processing lock before any work so concurrent mentions
	// on the same thread are excluded. Failure here is fatal (排他制御が
	// 崩れるため早期 abort) — we explicitly do NOT proceed with Q&A. The
	// returned restore func runs even on panic via defer.
	restore, err := d.acquireProcessing(ctx, ev)
	if err != nil {
		d.postFallback(ctx, ev, "processing transition", err)
		return fmt.Errorf("processing transition %s: %w", ev.Thread.String(), err)
	}
	defer restore()

	// #46: 👀 reaction on the PR mention. Issue mentions already get Project
	// Status feedback; PR threads otherwise stay silent until reply lands.
	// Best-effort — failures must not abort the run.
	d.tryReact(ctx, ev)

	// Worktree must resolve BEFORE session acquire so the session can be
	// keyed on the resolved cwd. The session_id is the JSONL filename under
	// ~/.claude/projects/<encoded-cwd>/; if the cwd has changed since the
	// previous turn (Backlog → In Review transition rotates the worktree),
	// resuming the old UUID would fail (#40 re-open).
	worktreePath, err := d.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID)
	if err != nil {
		d.postFallback(ctx, ev, "worktree resolve", err)
		return fmt.Errorf("worktree resolve %s: %w", ev.Thread.String(), err)
	}

	sessionID, isResume, err := d.sessions.Acquire(ctx, ev.Thread, worktreePath)
	if err != nil {
		d.postFallback(ctx, ev, "session acquire", err)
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
	})

	out, err := d.runner.Run(ctx, BotRunInput{
		Thread:       ev.Thread,
		WorktreePath: worktreePath,
		SessionID:    sessionID,
		IsResume:     isResume,
		Prompt:       prompt,
		Streaming:    streaming,
		ModelAlias:   ev.ModelAlias,
	})
	if err != nil {
		// #50 salvage: distinguish "claude exited cleanly but did
		// nothing visible" from a hard failure. The former is the only
		// shape worth retrying — every other error (timeout, exec crash,
		// resume-of-stale-session) means the user is staring at a silent
		// thread for reasons a second `claude -p --resume` would not
		// help with. We bail to fallback in those cases without spending
		// another claude turn.
		if !errors.Is(err, runner.ErrBotRunNoAction) {
			d.postFallback(ctx, ev, "claude run", err)
			return fmt.Errorf("claude run %s: %w", ev.Thread.String(), err)
		}
		out, err = d.salvageRetry(ctx, ev, worktreePath, sessionID, streaming, ev.ModelAlias)
		if err != nil {
			d.postFallback(ctx, ev, "claude salvage retry", err)
			return fmt.Errorf("claude salvage retry %s: %w", ev.Thread.String(), err)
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

	if err := d.postReply(ctx, ev, source, out.Reply); err != nil {
		// We still managed to compute a reply but couldn't post it. Try
		// the fallback so the user knows something went wrong.
		d.postFallback(ctx, ev, "comment post", err)
		return fmt.Errorf("post reply %s: %w", source.String(), err)
	}

	d.recordTurn(ctx, ev, quotaMode, state, throttleDecision, out)

	slog.InfoContext(ctx, "bot dispatch: replied",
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

// postReply dispatches the assistant reply to the right surface based on
// SourceKind. PR review-line mentions go to
// /pulls/{N}/comments/{review_comment_id}/replies so the answer lands in
// the same diff thread the user asked from; everything else (Issue
// conversation, PR conversation) goes through the standard
// /issues/{N}/comments path. A poster that does not implement
// ReviewReplyPoster silently degrades to the conversation comment — this
// keeps tests that supply a minimal fakePoster passing while production
// (IssueResponseClient) always implements both.
func (d *Dispatcher) postReply(ctx context.Context, ev MentionEvent, source ThreadKey, body string) error {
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
	return d.poster.Post(ctx, source, body)
}

// acquireProcessing flips the Project item's Status to the configured
// Processing option and returns a restore func that flips it back to the
// original status. The restore runs once even if called multiple times,
// and uses context.Background so cancellation of the run context cannot
// prevent the unlock — leaving Processing stuck would block all future
// mentions on the thread.
//
// Returns a no-op restore in any of the following cases:
//   - dispatcher was constructed without a ProjectStatusUpdater (legacy
//     tests or pre-#29 wiring),
//   - the MentionEvent lacks ProjectItemID / ItemStatusOptionID (synthesized
//     events from non-poller sources),
//   - the configured Processing option ID is empty (not configured),
//   - the original status is already Processing (no-op transition).
//
// In any other case, an UpdateStatus failure is returned to Handle so the
// run aborts before Q&A starts (#29 spec: 遷移失敗は早期 abort).
func (d *Dispatcher) acquireProcessing(ctx context.Context, ev MentionEvent) (func(), error) {
	noop := func() {}
	if d.projectStatus == nil || d.statusProcID == "" || d.projectID == "" || d.statusFieldID == "" {
		return noop, nil
	}
	if ev.ProjectItemID == "" || ev.ItemStatusOptionID == "" {
		return noop, nil
	}
	if ev.ItemStatusOptionID == d.statusProcID {
		return noop, nil
	}

	if err := d.projectStatus.UpdateStatus(ctx, d.projectID, ev.ProjectItemID, d.statusFieldID, d.statusProcID); err != nil {
		return noop, fmt.Errorf("set Processing: %w", err)
	}

	original := ev.ItemStatusOptionID
	itemID := ev.ProjectItemID
	var once sync.Once
	return func() {
		once.Do(func() {
			// Use a fresh context so a canceled run still releases the lock.
			restoreCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := d.projectStatus.UpdateStatus(restoreCtx, d.projectID, itemID, d.statusFieldID, original); err != nil {
				slog.WarnContext(ctx, "bot dispatch: restore status failed",
					"thread", ev.Thread.String(), "item", itemID, "target", original, "error", err)
			}
		})
	}, nil
}

// checkGuards is the throttle + cost-cap gate. It returns the loaded
// per-(thread, mode) quota state (so Handle does not have to re-read it),
// a gateOK flag signalling whether the dispatcher should proceed, and the
// throttle decision (carried forward so recordTurn can persist the
// rolled-over window). When Guard is nil — callers exercising the legacy
// unguarded path in tests — the gate is a no-op.
func (d *Dispatcher) checkGuards(ctx context.Context, ev MentionEvent, mode QuotaMode) (QuotaState, bool, ThrottleDecision, error) {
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
			notice := FormatCostCapNotice(costCap, state)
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

	throttleDecision := throttle.Check(state, d.now())
	switch throttleDecision.Action {
	case ThrottleSkipCooldown:
		// #87: silent-drop is intentional (the cooldown exists precisely
		// to avoid piling up replies during a burst), but the user needs
		// SOME signal that the mention reached the bot. A reply comment
		// would defeat the purpose — a reaction is the lightest possible
		// surface. We post it BEFORE returning gateOK=false so the
		// existing skip path (no claude run, no comment) is preserved.
		d.tryReactCooldown(ctx, ev)
		slog.InfoContext(ctx, "bot dispatch: skipped (cooldown)",
			"thread", ev.Thread.String(),
			"mode", string(mode),
			"comment_id", ev.CommentID,
		)
		return state, false, throttleDecision, nil
	case ThrottleSkipTurnCap:
		if !throttleDecision.WarningAlreadyPosted {
			if err := d.poster.Post(ctx, ev.ResolvedSource(), FormatTurnCapWarning(throttle)); err != nil {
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
func (d *Dispatcher) postFallback(ctx context.Context, ev MentionEvent, stage string, cause error) {
	slog.WarnContext(ctx, "bot dispatch: stage failed, posting fallback",
		"thread", ev.Thread.String(), "stage", stage, "error", cause)
	if d.poster == nil {
		return
	}
	if err := d.poster.Post(ctx, ev.ResolvedSource(), FormatFallback()); err != nil {
		slog.WarnContext(ctx, "bot dispatch: fallback post failed",
			"thread", ev.Thread.String(), "error", err)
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

func (w *worktreeResolver) Resolve(ctx context.Context, key ThreadKey, status string) (string, error) {
	return w.mgr.GetOrCreate(ctx, key, status, 0)
}
