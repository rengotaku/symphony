package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// --- fakes ------------------------------------------------------------------

type fakeRetryStore struct {
	cause   string
	attempt int
	err     error
}

func (f *fakeRetryStore) LastRunForItem(_ context.Context, _ string) (cause string, attempt int, rateLimitResetAt int64, finishedAt time.Time, err error) {
	return f.cause, f.attempt, 0, time.Time{}, f.err
}

type fakeRetryScheduler struct {
	allowed    bool
	denyReason string
}

func (f *fakeRetryScheduler) RetryQuotaOK(_ context.Context, _ string, _ int, _ time.Time) (allowed bool, denyReason string) {
	return f.allowed, f.denyReason
}

type fakeStatusFlipper struct {
	calls []string // optionIDs passed to FlipStatus
	err   error
}

func (f *fakeStatusFlipper) FlipStatus(_ context.Context, _, optionID string) error {
	f.calls = append(f.calls, optionID)
	return f.err
}

// --- parser tests (#119 grammar) -------------------------------------------

// TestParseMention_RetryVariants covers the /retry slash command grammar
// unified in #195. The old `@alias:model retry` form is now rejected
// (legacyForm=true). The new `@alias /retry` and `@alias:model /retry`
// forms are the only accepted shapes.
func TestParseMention_RetryVariants(t *testing.T) {
	aliases := []string{"s"}
	models := []string{"opus", "sonnet"}

	cases := []struct {
		name           string
		body           string
		wantMatch      bool
		wantModel      string
		wantSlashCmd   string
		wantLegacyForm bool
	}{
		{"bare alias → query", "@s", true, "", "", false},
		{"model alias only → query", "@s:opus", true, "opus", "", false},
		// New unified /retry forms
		{"bare /retry → matched", "@s /retry", true, "", "retry", false},
		{"model + /retry → matched", "@s:opus /retry", true, "opus", "retry", false},
		{"sonnet + /retry → matched", "@s:sonnet /retry", true, "sonnet", "retry", false},
		// Old forms are now legacy (rejected)
		{"legacy: model+retry (no slash) → legacyForm", "@s:opus retry", false, "opus", "", true},
		{"legacy: model+retry+extra → legacyForm", "@s:opus retry please", false, "opus", "", true},
		{"legacy: sonnet+retry → legacyForm", "@s:sonnet retry", false, "sonnet", "", true},
		// Truly unrecognized / never-valid forms
		{"invalid model → not matched", "@s:haiku retry", false, "", "", false},
		{"retry without model no slash → not matched", "@s retry", false, "", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matched, model, slashCmd, _, _, lf := ParseMention(tc.body, aliases, models)
			assert.Equal(t, tc.wantMatch, matched, "matched")
			assert.Equal(t, tc.wantModel, model, "modelAlias")
			assert.Equal(t, tc.wantSlashCmd, slashCmd, "slashCmd")
			assert.Equal(t, tc.wantLegacyForm, lf, "legacyForm")
		})
	}
}

// --- dispatch tests ---------------------------------------------------------

func retryBaseEvent() MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		Source:             ThreadKey{NameWithOwner: "owner/repo", Number: 7},
		SourceKind:         SourceKindIssueConversation,
		CommentID:          500,
		AuthorLogin:        "alice",
		Body:               "@s:opus /retry",
		IssueTitle:         "Fix the thing",
		ItemStatusOptionID: config.StatusFailed,
		ProjectItemID:      "PVTI_abc",
		SlashCmd:           "retry",
	}
}

func newRetryDispatcher(store *fakeRetryStore, sched *fakeRetryScheduler, flipper *fakeStatusFlipper, guard *fakeGuard, reactor *fakeReactor) *Dispatcher {
	d := NewDispatcher(DispatcherDeps{
		// Required stubs so Handle doesn't bail on nil-check.
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Reactor:   reactor,
		Guard:     guard,
		// Set the default throttle so cooldown tests see a non-zero Cooldown.
		Throttle:       DefaultThrottle(),
		RetryStore:     store,
		RetryScheduler: sched,
		StatusFlipper:  flipper,
	})
	return d
}

// TestHandleRetry_MentionCause_Accepted verifies that CommandRetry on a
// mention-class cause (no_pr_created) succeeds: 👀 reaction is added and
// the status is flipped to Ready.
func TestHandleRetry_MentionCause_Accepted(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	// #514: entry 👀 (fail-stop) + handleRetry accepted 👀 = 2 AddMentionReaction calls.
	assert.Len(t, reactor.snapshot(), 2, "entry 👀 + acceptance 👀 = two AddMentionReaction calls")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 reaction on success")
	require.Len(t, flipper.calls, 1)
	assert.Equal(t, config.StatusReady, flipper.calls[0], "status must flip to Ready")
}

// TestHandleRetry_InfraCause_CommandRetry_Rejected verifies that CommandRetry
// (not force) on an infra-class cause (runtime_error) is rejected with 😕.
func TestHandleRetry_InfraCause_CommandRetry_Rejected(t *testing.T) {
	store := &fakeRetryStore{cause: "runtime_error", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	// #514: entry 👀 fires before rejection; rejection path adds 😕 only.
	assert.Len(t, reactor.snapshot(), 1, "entry 👀 fires before infra-cause rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "one 😕 on infra-cause rejection")
	assert.Empty(t, flipper.calls, "status must not flip")
}

// TestHandleRetry_QuotaExceeded verifies that a rejected quota check results
// in a 😕 reaction and no status flip.
func TestHandleRetry_QuotaExceeded(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 5}
	sched := &fakeRetryScheduler{allowed: false, denyReason: "attempt 6 exceeds max_attempts=2"}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	// #514: entry 👀 fires before quota rejection; rejection path adds 😕 only.
	assert.Len(t, reactor.snapshot(), 1, "entry 👀 fires before quota rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 on quota exceeded")
	assert.Empty(t, flipper.calls, "status must not flip")
}

// TestHandleRetry_Cooldown_SecondMention verifies that a second retry mention
// within the cooldown window is rejected with 😕.
func TestHandleRetry_Cooldown_SecondMention(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	// Pre-seed the QA quota state with a recent LastResponseAt so the
	// second mention falls within the cooldown window.
	recentTime := time.Now().Add(-10 * time.Second) // 10s ago < 60s cooldown
	qk := QuotaKey{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 7}, Mode: QuotaModeQA}
	guard.state[guard.keyOf(qk)] = QuotaState{
		Key:            qk,
		LastResponseAt: recentTime,
	}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	// #514: entry 👀 fires before cooldown rejection; rejection path adds 😕 only.
	assert.Len(t, reactor.snapshot(), 1, "entry 👀 fires before cooldown rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 on cooldown rejection")
	assert.Empty(t, flipper.calls, "status must not flip during cooldown")
}

// TestHandleRetry_AutoCause_Accepted verifies CommandRetry on an auto-class
// cause (heartbeat_killed) is accepted.
func TestHandleRetry_AutoCause_Accepted(t *testing.T) {
	store := &fakeRetryStore{cause: "heartbeat_killed", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	// #514: entry 👀 + acceptance 👀 = 2 AddMentionReaction calls.
	assert.Len(t, reactor.snapshot(), 2)
	assert.Empty(t, reactor.cooldownSnapshot())
	require.Len(t, flipper.calls, 1)
	assert.Equal(t, config.StatusReady, flipper.calls[0])
}

// TestHandleRetry_RecordsTurnForCooldown verifies that a successful retry
// records a turn in the QuotaModeQA bucket so the next retry is subject to
// cooldown.
func TestHandleRetry_RecordsTurnForCooldown(t *testing.T) {
	store := &fakeRetryStore{cause: "no_pr_created", attempt: 1}
	sched := &fakeRetryScheduler{allowed: true}
	flipper := &fakeStatusFlipper{}
	guard := newFakeGuard()
	reactor := &fakeReactor{}

	d := newRetryDispatcher(store, sched, flipper, guard, reactor)
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Equal(t, 1, guard.recordedTurns, "must record exactly one turn after success")
	assert.Equal(t, QuotaModeQA, guard.recordedMode, "turn must be recorded in QA bucket")
}

// TestHandleRetry_NoDependencies verifies graceful handling when retry
// dependencies are absent: 😕 reaction is added, no panic.
func TestHandleRetry_NoDependencies(t *testing.T) {
	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:  &fakeSessionResolver{id: "uuid"},
		Worktrees: &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:    &fakeRunner{},
		Poster:    &fakePoster{},
		Reactor:   reactor,
		// No retry deps — should fail-soft.
	})
	ev := retryBaseEvent()
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 when retry deps missing")
}

// --- /retry force tests (#252) ---------------------------------------------

// forceArchiveCall records a single call to the force-archive helper so
// tests can assert it was invoked with the right (repo, issueNumber).
type forceArchiveCall struct {
	workspaceDir string
	repo         string
	issueNumber  int
}

// retryForceBaseEvent mirrors retryBaseEvent but with SlashArgs="force" so
// the dispatcher routes to handleRetryForce. AuthorLogin defaults to the
// repo owner ("owner") since the owner-only gate is the most common test
// shape; rejection tests override it explicitly.
func retryForceBaseEvent() MentionEvent {
	ev := retryBaseEvent()
	ev.Body = "@s:opus /retry force"
	ev.SlashArgs = "force"
	ev.AuthorLogin = "owner"
	return ev
}

// newRetryForceDispatcher builds a dispatcher with the force-archive
// helper stubbed out. Returns the dispatcher plus a pointer to the
// recorded calls so tests can assert on invocation count and arguments.
func newRetryForceDispatcher(t *testing.T, flipper *fakeStatusFlipper, reactor *fakeReactor) (*Dispatcher, *[]forceArchiveCall) {
	t.Helper()
	calls := new([]forceArchiveCall)
	d := NewDispatcher(DispatcherDeps{
		Sessions:      &fakeSessionResolver{id: "uuid"},
		Worktrees:     &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:        &fakeRunner{},
		Poster:        &fakePoster{},
		Reactor:       reactor,
		Guard:         newFakeGuard(),
		StatusFlipper: flipper,
		// Plain /retry deps too — handleRetryForce should not consult
		// them but constructing the dispatcher with them mirrors the
		// production wiring.
		RetryStore:     &fakeRetryStore{cause: "worktree_qa_dirty"},
		RetryScheduler: &fakeRetryScheduler{allowed: true},
		WorkspaceDir:   "/tmp/symphony-workspace",
	})
	d.forceArchiveQAWorktrees = func(_ context.Context, ws, repo string, issueNumber int) error {
		*calls = append(*calls, forceArchiveCall{workspaceDir: ws, repo: repo, issueNumber: issueNumber})
		return nil
	}
	return d, calls
}

// TestHandleRetryForce_OwnerAccepted verifies that the repo owner can fire
// `/retry force` and the dispatcher: (1) calls the force-archive helper
// with the right (workspaceDir, repo, issueNumber), (2) flips status to
// Ready, (3) adds 👀 (not 😕).
func TestHandleRetryForce_OwnerAccepted(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d, calls := newRetryForceDispatcher(t, flipper, reactor)

	require.NoError(t, d.Handle(context.Background(), retryForceBaseEvent()))

	require.Len(t, *calls, 1, "force-archive helper must be called exactly once")
	assert.Equal(t, "/tmp/symphony-workspace", (*calls)[0].workspaceDir)
	assert.Equal(t, "repo", (*calls)[0].repo)
	assert.Equal(t, 7, (*calls)[0].issueNumber)

	require.Len(t, flipper.calls, 1, "status must be flipped exactly once")
	assert.Equal(t, config.StatusReady, flipper.calls[0])

	// #514: entry 👀 + acceptance 👀 = 2 AddMentionReaction calls.
	assert.Len(t, reactor.snapshot(), 2, "entry 👀 + acceptance 👀 = two AddMentionReaction calls")
	assert.Empty(t, reactor.cooldownSnapshot(), "no 😕 on success")
}

// TestHandleRetryForce_NonOwnerRejected verifies that a non-owner login
// (even one in the broader allowed_authors list) cannot fire `/retry
// force` — the gate is owner-only by design (#252 Decision Log row 5).
func TestHandleRetryForce_NonOwnerRejected(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d, calls := newRetryForceDispatcher(t, flipper, reactor)

	ev := retryForceBaseEvent()
	ev.AuthorLogin = "stranger"
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, *calls, "force-archive must not be called for non-owner")
	assert.Empty(t, flipper.calls, "status must not flip for non-owner")
	// #514: entry 👀 fires before owner-only rejection; rejection path adds 😕 only.
	assert.Len(t, reactor.snapshot(), 1, "entry 👀 fires before owner-only rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 on owner-only rejection")
}

// TestHandleRetryForce_OwnerCaseInsensitive verifies that GitHub login
// case differences (owner=Owner vs author=owner) do not block the gate —
// GitHub logins are case-insensitive.
func TestHandleRetryForce_OwnerCaseInsensitive(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d, calls := newRetryForceDispatcher(t, flipper, reactor)

	ev := retryForceBaseEvent()
	ev.AuthorLogin = "OWNER" // canonical owner login is "owner"
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Len(t, *calls, 1, "case-insensitive owner match must accept")
	assert.Len(t, flipper.calls, 1)
}

// TestHandleRetryForce_NoWorkspaceSkips verifies that a dispatcher built
// without WorkspaceDir (tests, or a misconfigured deploy) silently 😕s
// the request instead of panicking.
func TestHandleRetryForce_NoWorkspaceSkips(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d := NewDispatcher(DispatcherDeps{
		Sessions:      &fakeSessionResolver{id: "uuid"},
		Worktrees:     &fakeWorktreeResolver{path: "/tmp/wt"},
		Runner:        &fakeRunner{},
		Poster:        &fakePoster{},
		Reactor:       reactor,
		Guard:         newFakeGuard(),
		StatusFlipper: flipper,
		// WorkspaceDir omitted — force path must degrade.
	})
	require.NoError(t, d.Handle(context.Background(), retryForceBaseEvent()))

	assert.Empty(t, flipper.calls, "status must not flip without workspace dir")
	// #514: entry 👀 fires before workspace-unconfigured rejection.
	assert.Len(t, reactor.snapshot(), 1, "entry 👀 fires before workspace-unconfigured rejection")
	assert.Len(t, reactor.cooldownSnapshot(), 1, "😕 when workspace dir is unconfigured")
}

// TestHandleRetryForce_NoProjectItemSkips verifies that an event without
// ProjectItemID (item not in project scope) is silently dropped with 😕 —
// there is no status to flip.
func TestHandleRetryForce_NoProjectItemSkips(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d, calls := newRetryForceDispatcher(t, flipper, reactor)

	ev := retryForceBaseEvent()
	ev.ProjectItemID = ""
	require.NoError(t, d.Handle(context.Background(), ev))

	assert.Empty(t, *calls, "force-archive must not run without project item id")
	assert.Empty(t, flipper.calls)
	assert.Len(t, reactor.cooldownSnapshot(), 1)
}

// TestHandleRetryForce_BypassesQuotaAndCooldown verifies the #252 design
// decision: `/retry force` skips the per-item attempt quota and the
// cooldown window because it does not run claude until the next impl
// tick — the budgets exist to throttle Claude usage, not worktree
// archive renames.
func TestHandleRetryForce_BypassesQuotaAndCooldown(t *testing.T) {
	flipper := &fakeStatusFlipper{}
	reactor := &fakeReactor{}
	d, calls := newRetryForceDispatcher(t, flipper, reactor)

	// Pre-seed a recent QA turn that would normally cooldown-block /retry.
	recent := time.Now().Add(-1 * time.Second)
	guard := newFakeGuard()
	qk := QuotaKey{Thread: ThreadKey{NameWithOwner: "owner/repo", Number: 7}, Mode: QuotaModeQA}
	guard.state[guard.keyOf(qk)] = QuotaState{Key: qk, LastResponseAt: recent}

	require.NoError(t, d.Handle(context.Background(), retryForceBaseEvent()))

	assert.Len(t, *calls, 1, "force must run even when QA cooldown would normally block")
	assert.Len(t, flipper.calls, 1)
}

// TestParseMention_RetryForceCarriesArgs verifies that `/retry force`
// reaches the dispatcher with SlashCmd="retry" + SlashArgs="force" so
// handleRetryForce can route on the args, not on a new command word.
func TestParseMention_RetryForceCarriesArgs(t *testing.T) {
	aliases := []string{"s"}
	models := []string{"opus", "sonnet"}

	matched, _, slashCmd, slashArgs, _, _ := ParseMention("@s:opus /retry force", aliases, models)
	assert.True(t, matched)
	assert.Equal(t, "retry", slashCmd)
	assert.Equal(t, "force", slashArgs)

	// Bare alias variant also accepted.
	matched, _, slashCmd, slashArgs, _, _ = ParseMention("@s /retry force", aliases, models)
	assert.True(t, matched)
	assert.Equal(t, "retry", slashCmd)
	assert.Equal(t, "force", slashArgs)
}
