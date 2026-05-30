package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

func TestHasSkipTasksMarker(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		body := "# Title\n\nContent.\n\n<!-- symphony:skip-tasks -->"
		assert.True(t, HasSkipTasksMarker(body))
	})
	t.Run("absent", func(t *testing.T) {
		assert.False(t, HasSkipTasksMarker("# Title\n\nContent."))
	})
	t.Run("empty body", func(t *testing.T) {
		assert.False(t, HasSkipTasksMarker(""))
	})
}

func TestUpsertSkipTasksMarker_AppendsWhenAbsent(t *testing.T) {
	body := "# Title\n\nContent."
	result := UpsertSkipTasksMarker(body)
	assert.Contains(t, result, SkipTasksMarker)
	assert.True(t, strings.HasPrefix(result, "# Title"))
	assert.Equal(t, 1, strings.Count(result, SkipTasksMarker))
}

func TestUpsertSkipTasksMarker_IdempotentWhenPresent(t *testing.T) {
	body := "# Title\n\nContent.\n\n" + SkipTasksMarker
	result := UpsertSkipTasksMarker(body)
	assert.Equal(t, body, result, "body unchanged when marker already present")
	assert.Equal(t, 1, strings.Count(result, SkipTasksMarker))
}

func TestUpsertSkipTasksMarker_EmptyBody(t *testing.T) {
	result := UpsertSkipTasksMarker("")
	assert.Equal(t, SkipTasksMarker, result)
}

func TestHasAllowedRocketReaction(t *testing.T) {
	t.Run("rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "alice"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket from non-allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "stranger"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("non-rocket from allowed user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "heart", User: &commentUser{Login: "alice"}},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("rocket case-insensitive author", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: &commentUser{Login: "ALICE"}},
		}
		assert.True(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
	t.Run("empty reactions", func(t *testing.T) {
		assert.False(t, HasAllowedRocketReaction(nil, []string{"alice"}))
	})
	t.Run("missing user", func(t *testing.T) {
		reactions := []ghReaction{
			{Content: "rocket", User: nil},
		}
		assert.False(t, HasAllowedRocketReaction(reactions, []string{"alice"}))
	})
}

// rocketTestEnv encapsulates a fake GitHub backend and tracks observed calls
// so each test can assert on the side effects of BacklogRocketRunner.Dispatch.
type rocketTestEnv struct {
	mu             sync.Mutex
	reactions      []ghReaction
	body           string
	patchedBodies  []string
	getCalls       int
	patchCalls     int
	reactionsCalls int
	srv            *httptest.Server
}

func newRocketTestEnv(t *testing.T, reactions []ghReaction, body string) *rocketTestEnv {
	t.Helper()
	env := &rocketTestEnv{reactions: reactions, body: body}
	env.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		defer env.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/reactions"):
			env.reactionsCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(env.reactions)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/"):
			env.getCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"body": env.body})
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/issues/"):
			env.patchCalls++
			b, _ := io.ReadAll(r.Body)
			var p map[string]string
			_ = json.Unmarshal(b, &p)
			env.patchedBodies = append(env.patchedBodies, p["body"])
			env.body = p["body"]
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(env.srv.Close)
	return env
}

func (e *rocketTestEnv) httpClient() *http.Client {
	return &http.Client{Transport: &rewriteToServer{target: e.srv.URL}}
}

// fakeProjectUpdater records FlipStatus calls.
type fakeProjectUpdater struct {
	mu    sync.Mutex
	flips []fakeFlip
	err   error
}

type fakeFlip struct {
	itemID   string
	optionID string
}

func (u *fakeProjectUpdater) FlipStatus(_ context.Context, itemID, optionID string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.flips = append(u.flips, fakeFlip{itemID: itemID, optionID: optionID})
	return u.err
}

func newTestRocketRunner(t *testing.T, env *rocketTestEnv, poster CommentPoster, updater BacklogRocketProjectUpdater) *BacklogRocketRunner {
	t.Helper()
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("gh_classic_token", "test-token")
		c.Set("status_ready_id", "ready-id")
		c.Set("bot.allowed_authors", []string{"alice"})
		return c
	}()
	r := NewBacklogRocketRunner(cfg, poster, updater)
	r.WithHTTPClient(env.httpClient())
	return r
}

func rocketTestItem() Item {
	return Item{
		ProjectItemID:  "item-1",
		URL:            "https://github.com/o/r/issues/7",
		Title:          "feat: x",
		StatusOptionID: config.StatusBacklog,
		Thread:         ThreadKey{NameWithOwner: "o/r", Number: 7},
	}
}

func TestBacklogRocketRunner_Dispatch_NoRocket(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, "# Title")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when no rocket")
	assert.Empty(t, updater.flips, "no flip when no rocket")
	assert.Empty(t, poster.posts)
}

func TestBacklogRocketRunner_Dispatch_RocketFromNonAllowed(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "stranger"}},
	}, "# Title")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when rocket is from non-allowed user")
	assert.Empty(t, updater.flips)
}

func TestBacklogRocketRunner_Dispatch_HappyPath(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\nImplement feature X.")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Equal(t, 1, env.patchCalls, "exactly one PATCH")
	assert.Contains(t, env.patchedBodies[0], SkipTasksMarker)
	require.Len(t, updater.flips, 1)
	assert.Equal(t, "item-1", updater.flips[0].itemID)
	assert.Equal(t, "ready-id", updater.flips[0].optionID)
	// #257: ack comment is posted immediately on 🚀 detection.
	require.Len(t, poster.posts, 1, "ack comment must be posted when 🚀 is detected")
	assert.Contains(t, poster.posts[0], "受理")
}

func TestBacklogRocketRunner_Dispatch_Idempotent(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\nDone.\n\n"+SkipTasksMarker)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	// Simulate a previously-processed issue: bot_events record proves the
	// marker was bot-added (not manually inserted), so the Marker Eraser
	// (#334) must skip and the idempotent guard fires normally.
	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when marker bot-added (events exist)")
	assert.Empty(t, updater.flips, "no flip when marker bot-added")
	assert.Empty(t, poster.posts, "no notification when marker bot-added")
}

func TestBacklogRocketRunner_Dispatch_EmptyBodyPostsWarning(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Equal(t, 1, env.patchCalls, "marker still added even when body is empty")
	require.Len(t, updater.flips, 1, "still flips to Ready when body is empty")
	// #257: ack comment + empty body warning = 2 posts.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0], "受理", "first post is the ack comment")
	assert.Contains(t, poster.posts[1], "issue body が空")
}

// TestBacklogRocketRunner_Dispatch_AckComment verifies that an ack comment is
// posted immediately when a 🚀 reaction is detected (#257), before the body
// PATCH and status flip.
func TestBacklogRocketRunner_Dispatch_AckComment(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Implement X")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Len(t, poster.posts, 1, "exactly one ack comment must be posted")
	assert.Contains(t, poster.posts[0], "受理", "ack comment must contain 受理")
	assert.Contains(t, poster.posts[0], "処理中", "ack comment must tell user processing is underway")
}

// TestBacklogRocketRunner_Dispatch_AckFailureDoesNotBlockFlip verifies that a
// poster error when posting the ack comment does not prevent the status flip
// from completing (#257).
func TestBacklogRocketRunner_Dispatch_AckFailureDoesNotBlockFlip(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Implement X")
	poster := &fakePoster{err: errors.New("network error")}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err, "ack post failure must not propagate as Dispatch error")

	require.Equal(t, 1, env.patchCalls, "body must still be PATCHed after ack failure")
	require.Len(t, updater.flips, 1, "status must still be flipped after ack failure")
}

// newInMemoryEvents opens an in-memory SQLite store and returns an EventRecorder
// backed by it. The store is closed automatically via t.Cleanup.
func newInMemoryEvents(t *testing.T) *EventRecorder {
	t.Helper()
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	return NewEventRecorder(ms)
}

// TestBacklogRocketRunner_Dispatch_MarkerPresentNoFlipEvent_RetriesFlip verifies
// the #359 fix: when the skip-tasks marker is already in the body (body PATCH
// from a prior tick) but no bot.backlog_rocket.flip event was recorded (prior
// FlipStatus call failed), the runner retries the flip without re-patching the
// body. The Marker Eraser must NOT fire because marker_added was recorded.
func TestBacklogRocketRunner_Dispatch_MarkerPresentNoFlipEvent_RetriesFlip(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()
	// Simulate: marker_added recorded (body was patched) but flip not recorded
	// (FlipStatus failed in the prior tick).
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.marker_added", WithEventActor("bot"))

	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "body must NOT be re-PATCHed when marker already present")
	require.Len(t, updater.flips, 1, "flip must be retried when marker present but no flip event")
	assert.Equal(t, "item-1", updater.flips[0].itemID)
	assert.Equal(t, "ready-id", updater.flips[0].optionID)
	assert.Empty(t, poster.posts, "no ack comment on flip retry (marker already in body)")

	// After retry succeeds, the flip event must be recorded.
	evts, evErr := events.store.ListBotEvents(ctx, rocketTestItem().Thread.String(), 10)
	require.NoError(t, evErr)
	var eventTypes []string
	for _, e := range evts {
		eventTypes = append(eventTypes, e.Event)
	}
	assert.Contains(t, eventTypes, "bot.backlog_rocket.flip", "flip event must be recorded after successful retry")
}

// TestBacklogRocketRunner_Dispatch_MarkerAndFlipPresent_FullySkips verifies that
// when both the skip-tasks marker and the flip event are present, Dispatch is a
// complete no-op (no body PATCH, no FlipStatus call, no comments) — satisfying
// the "2nd tick skip" requirement of #359.
func TestBacklogRocketRunner_Dispatch_MarkerAndFlipPresent_FullySkips(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()
	// Simulate: tick 1 succeeded — both events are recorded.
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.marker_added", WithEventActor("bot"))
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	// Tick 2: dispatch must be a complete no-op.
	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH on 2nd tick when already fully dispatched")
	assert.Empty(t, updater.flips, "no flip on 2nd tick when already fully dispatched")
	assert.Empty(t, poster.posts, "no comment on 2nd tick when already fully dispatched")
}

// TestBacklogRocketRunner_Dispatch_MarkerAddedEventPreventsMarkerEraser verifies
// the core #359 fix: when bot.backlog_rocket.marker_added is recorded (body
// was PATCHed in a prior tick but flip failed), the Marker Eraser must NOT
// remove the bot-added marker. This is the primary guard against the infinite
// loop: without this fix the eraser would erase → re-patch → flip fail → repeat.
func TestBacklogRocketRunner_Dispatch_MarkerAddedEventPreventsMarkerEraser(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	// No rocket reaction on first sub-test so the flip path is not triggered.
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()
	// Only marker_added is recorded — flip was never done.
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.marker_added", WithEventActor("bot"))

	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)

	// The Marker Eraser must NOT fire: HasAnyEvent = true (marker_added recorded).
	assert.Equal(t, 0, env.patchCalls, "Marker Eraser must NOT remove the bot-added marker")
	assert.Empty(t, poster.posts, "Marker Eraser must NOT post notification when events exist")
	assert.Empty(t, updater.flips, "no flip: no rocket reaction in this sub-test")
}

// TestBacklogRocketRunner_Dispatch_FlipFailRecordsMarkerAddedEvent verifies that
// when the full dispatch path runs (no marker in body), the marker_added event
// IS recorded after PatchIssueBody so the Marker Eraser is blocked on the next
// tick — even when the subsequent FlipStatus call fails (#359).
func TestBacklogRocketRunner_Dispatch_FlipFailRecordsMarkerAddedEvent(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Spec\n\nDo the thing.")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{err: errors.New("flip failed")}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()

	err := r.Dispatch(ctx, rocketTestItem())
	require.Error(t, err, "Dispatch must return error when FlipStatus fails")

	// Body was PATCHed.
	require.Equal(t, 1, env.patchCalls, "body must be PATCHed before flip is attempted")
	// marker_added must be recorded so the Marker Eraser is blocked on the next tick.
	evts, evErr := events.store.ListBotEvents(ctx, rocketTestItem().Thread.String(), 10)
	require.NoError(t, evErr)
	var eventTypes []string
	for _, e := range evts {
		eventTypes = append(eventTypes, e.Event)
	}
	assert.Contains(t, eventTypes, "bot.backlog_rocket.marker_added",
		"marker_added event must be recorded even when FlipStatus fails")
	assert.NotContains(t, eventTypes, "bot.backlog_rocket.flip",
		"flip event must NOT be recorded when FlipStatus fails")
}

// TestRemoveSkipTasksMarker covers the pure string manipulation helper (#334).
func TestRemoveSkipTasksMarker(t *testing.T) {
	t.Run("removes marker when present", func(t *testing.T) {
		body := "# Title\n\nContent.\n\n" + SkipTasksMarker
		result := RemoveSkipTasksMarker(body)
		assert.NotContains(t, result, SkipTasksMarker)
		assert.Contains(t, result, "Content.")
	})
	t.Run("no-op when absent", func(t *testing.T) {
		body := "# Title\n\nContent."
		assert.Equal(t, body, RemoveSkipTasksMarker(body))
	})
	t.Run("empty body", func(t *testing.T) {
		assert.Equal(t, "", RemoveSkipTasksMarker(""))
	})
	t.Run("only marker becomes empty", func(t *testing.T) {
		result := RemoveSkipTasksMarker(SkipTasksMarker)
		assert.Equal(t, "", result)
	})
}

// TestBacklogRocketRunner_Dispatch_MarkerEraser_ErasesManualMarker verifies that
// a manually-inserted skip-tasks marker (no prior bot_events) is removed and the
// user is notified (#334). No 🚀 reaction is present so the 🚀 fast-path is not
// triggered.
func TestBacklogRocketRunner_Dispatch_MarkerEraser_ErasesManualMarker(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)
	// No events wired → HasAnyEvent returns false → eraser fires.

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	require.Equal(t, 1, env.patchCalls, "marker eraser must PATCH the body to remove the marker")
	assert.NotContains(t, env.patchedBodies[0], SkipTasksMarker, "patched body must not contain the marker")
	require.Len(t, poster.posts, 1, "user must be notified about the removed marker")
	assert.Contains(t, poster.posts[0], "手動で挿入されていたため自動除去", "notification must explain the erasure")
	assert.Empty(t, updater.flips, "no status flip without 🚀 reaction")
}

// TestBacklogRocketRunner_Dispatch_MarkerEraser_SkipsWhenEventsExist verifies
// that the Marker Eraser does NOT remove a marker when bot_events exist for the
// thread — the marker was bot-added as part of a prior 🚀 flow (#334).
func TestBacklogRocketRunner_Dispatch_MarkerEraser_SkipsWhenEventsExist(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()
	// Pre-record an event to simulate a previously-processed issue.
	events.Record(ctx, rocketTestItem().Thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "eraser must not PATCH when events exist (bot-added marker)")
	assert.Empty(t, poster.posts, "eraser must not notify when events exist")
	assert.Empty(t, updater.flips, "no flip without 🚀 reaction")
}

// TestBacklogRocketRunner_Dispatch_MarkerEraser_ThenRocket verifies the combined
// scenario: marker was manually inserted AND the user adds a 🚀 reaction in the
// same tick. The eraser removes the marker, then 🚀 processing runs normally and
// adds the marker back (#334).
func TestBacklogRocketRunner_Dispatch_MarkerEraser_ThenRocket(t *testing.T) {
	body := "# Spec\n\nDo the thing.\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)
	// No events wired → eraser fires first, then 🚀 processing continues.

	err := r.Dispatch(context.Background(), rocketTestItem())
	require.NoError(t, err)

	// PATCH 1: eraser removes marker. PATCH 2: 🚀 runner adds marker back.
	require.Equal(t, 2, env.patchCalls, "two PATCHes: eraser removal + 🚀 marker addition")
	assert.NotContains(t, env.patchedBodies[0], SkipTasksMarker, "first PATCH removes the marker")
	assert.Contains(t, env.patchedBodies[1], SkipTasksMarker, "second PATCH adds the marker back")
	require.Len(t, updater.flips, 1, "status must flip to Ready after 🚀")
	// Two posts: eraser notification + 🚀 ack comment.
	require.Len(t, poster.posts, 2, "eraser notification + 🚀 ack comment")
	assert.Contains(t, poster.posts[0], "手動で挿入されていたため自動除去", "first post is eraser notification")
	assert.Contains(t, poster.posts[1], "受理", "second post is 🚀 ack comment")
}

// TestBacklogRocketRunner_Dispatch_MarkerEraser_RecordsEvent verifies that the
// Marker Eraser records a bot.marker_eraser.applied event for idempotency (#334):
// a bot restart re-detects the issue but HasAnyEvent returns true, preventing
// a duplicate notification.
func TestBacklogRocketRunner_Dispatch_MarkerEraser_RecordsEvent(t *testing.T) {
	body := "# Spec\n\n" + SkipTasksMarker
	env := newRocketTestEnv(t, []ghReaction{}, body)
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	events := newInMemoryEvents(t)
	r.WithEventRecorder(events)
	ctx := context.Background()

	err := r.Dispatch(ctx, rocketTestItem())
	require.NoError(t, err)
	require.Equal(t, 1, env.patchCalls, "eraser must patch")
	require.Len(t, poster.posts, 1, "eraser must notify")

	// Simulate bot restart: call Dispatch again for the same issue.
	// The erased body is now in env; body no longer contains the marker,
	// so the eraser won't fire again even without the event check.
	// But the event is recorded to guard against race / re-insertion.
	evts, err := events.store.ListBotEvents(ctx, rocketTestItem().Thread.String(), 10)
	require.NoError(t, err)
	require.Len(t, evts, 1)
	assert.Equal(t, "bot.marker_eraser.applied", evts[0].Event)
}

// TestBacklogRocketRunner_RecordReactions_SkipReasons verifies that recordReactions
// sets the correct skip_reason for each reaction category (#449):
//   - non-🚀 reaction → "not_rocket_reaction"
//   - 🚀 from non-allowed user → "reactor_not_allowed"
//   - first 🚀 from allowed user → empty (this is the dispatch trigger)
//   - second 🚀 from allowed user → "duplicate_rocket"
func TestBacklogRocketRunner_RecordReactions_SkipReasons(t *testing.T) {
	now := time.Now()
	env := newRocketTestEnv(t, []ghReaction{
		{ID: 1, Content: "heart", User: &commentUser{Login: "alice"}, CreatedAt: now},
		{ID: 2, Content: "rocket", User: &commentUser{Login: "stranger"}, CreatedAt: now},
		{ID: 3, Content: "rocket", User: &commentUser{Login: "alice"}, CreatedAt: now},
		{ID: 4, Content: "rocket", User: &commentUser{Login: "alice"}, CreatedAt: now},
	}, "# Title\n\nSpec.")
	poster := &fakePoster{}
	updater := &fakeProjectUpdater{}
	r := newTestRocketRunner(t, env, poster, updater)

	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	rec := detectionevent.NewRecorder(ms)
	r.WithDetectionRecorder(rec)

	ctx := context.Background()
	require.NoError(t, r.Dispatch(ctx, rocketTestItem()))

	rows, listErr := ms.ListDetectionEvents(ctx, metrics.DetectionEventsFilter{Limit: 20})
	require.NoError(t, listErr)
	require.Len(t, rows, 4)

	byID := make(map[string]metrics.DetectionEvent)
	for _, row := range rows {
		byID[row.ExternalID] = row
	}

	assert.Equal(t, "not_rocket_reaction", byID["1"].SkipReason, "non-rocket reaction")
	assert.Equal(t, "reactor_not_allowed", byID["2"].SkipReason, "rocket from non-allowed user")
	assert.Empty(t, byID["3"].SkipReason, "first allowed rocket: no skip reason (dispatch trigger)")
	assert.Equal(t, "duplicate_rocket", byID["4"].SkipReason, "second allowed rocket")
}
