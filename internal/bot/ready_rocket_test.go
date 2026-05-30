package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

// --- marker helpers ---

func TestHasRocketReadyWarnedMarker(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		body := "# Title\n\n<!-- symphony:rocket-ready-warned -->"
		assert.True(t, HasRocketReadyWarnedMarker(body))
	})
	t.Run("absent", func(t *testing.T) {
		assert.False(t, HasRocketReadyWarnedMarker("# Title\n\nContent."))
	})
	t.Run("empty body", func(t *testing.T) {
		assert.False(t, HasRocketReadyWarnedMarker(""))
	})
}

func TestUpsertRocketReadyWarnedMarker_AppendsWhenAbsent(t *testing.T) {
	body := "# Title\n\nContent."
	result := UpsertRocketReadyWarnedMarker(body)
	assert.Contains(t, result, RocketReadyWarnedMarker)
	assert.Equal(t, 1, countOccurrences(result, RocketReadyWarnedMarker))
}

func TestUpsertRocketReadyWarnedMarker_IdempotentWhenPresent(t *testing.T) {
	body := "# Title\n\nContent.\n\n" + RocketReadyWarnedMarker
	result := UpsertRocketReadyWarnedMarker(body)
	assert.Equal(t, body, result)
	assert.Equal(t, 1, countOccurrences(result, RocketReadyWarnedMarker))
}

func TestUpsertRocketReadyWarnedMarker_EmptyBody(t *testing.T) {
	result := UpsertRocketReadyWarnedMarker("")
	assert.Equal(t, RocketReadyWarnedMarker, result)
}

// countOccurrences counts non-overlapping occurrences of sub in s.
func countOccurrences(s, sub string) int {
	count := 0
	idx := 0
	for {
		pos := indexFrom(s, sub, idx)
		if pos < 0 {
			break
		}
		count++
		idx = pos + len(sub)
	}
	return count
}

func indexFrom(s, sub string, from int) int {
	if from >= len(s) {
		return -1
	}
	idx := 0
	for i := from; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			idx = i
			return idx
		}
	}
	return -1
}

// --- ReadyRocketRunner.Dispatch tests ---

func newTestReadyRocketRunner(t *testing.T, env *rocketTestEnv, poster CommentPoster) *ReadyRocketRunner {
	t.Helper()
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("gh_classic_token", "test-token")
		c.Set("status_ready_id", "ready-id")
		c.Set("bot.allowed_authors", []string{"alice"})
		return c
	}()
	r := NewReadyRocketRunner(cfg, poster)
	r.WithHTTPClient(env.httpClient())
	return r
}

func readyRocketTestItem() Item {
	return Item{
		ProjectItemID:  "item-1",
		URL:            "https://github.com/o/r/issues/7",
		Title:          "feat: x",
		StatusOptionID: "ready-id",
		Thread:         ThreadKey{NameWithOwner: "o/r", Number: 7},
	}
}

// TestReadyRocketRunner_Dispatch_NoRocket: no 🚀 reaction → no-op.
func TestReadyRocketRunner_Dispatch_NoRocket(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "heart", User: &commentUser{Login: "alice"}},
	}, "# Title")
	poster := &fakePoster{}
	r := newTestReadyRocketRunner(t, env, poster)

	err := r.Dispatch(context.Background(), readyRocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when no rocket")
	assert.Empty(t, poster.posts, "no comment when no rocket")
}

// TestReadyRocketRunner_Dispatch_RocketFromNonAllowed: non-allowed user 🚀 → no-op.
func TestReadyRocketRunner_Dispatch_RocketFromNonAllowed(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "stranger"}},
	}, "# Title")
	poster := &fakePoster{}
	r := newTestReadyRocketRunner(t, env, poster)

	err := r.Dispatch(context.Background(), readyRocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls)
	assert.Empty(t, poster.posts)
}

// TestReadyRocketRunner_Dispatch_HappyPath: Ready + allowed 🚀 + no marker
// → post guide comment + add warned marker.
func TestReadyRocketRunner_Dispatch_HappyPath(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\nSome spec.")
	poster := &fakePoster{}
	r := newTestReadyRocketRunner(t, env, poster)

	err := r.Dispatch(context.Background(), readyRocketTestItem())
	require.NoError(t, err)

	require.Len(t, poster.posts, 1, "exactly one guide comment posted")
	assert.Contains(t, poster.posts[0], "Backlog", "comment mentions Backlog")
	assert.Contains(t, poster.posts[0], "🚀", "comment mentions rocket")

	require.Equal(t, 1, env.patchCalls, "body patched once to add marker")
	assert.Contains(t, env.patchedBodies[0], RocketReadyWarnedMarker)
}

// TestReadyRocketRunner_Dispatch_Idempotent: warned marker already present → no-op.
func TestReadyRocketRunner_Dispatch_Idempotent(t *testing.T) {
	env := newRocketTestEnv(t, []ghReaction{
		{Content: "rocket", User: &commentUser{Login: "alice"}},
	}, "# Title\n\n"+RocketReadyWarnedMarker)
	poster := &fakePoster{}
	r := newTestReadyRocketRunner(t, env, poster)

	err := r.Dispatch(context.Background(), readyRocketTestItem())
	require.NoError(t, err)

	assert.Equal(t, 0, env.patchCalls, "no PATCH when marker already present")
	assert.Empty(t, poster.posts, "no comment when marker already present")
}

// TestReadyRocketRunner_RecordReactions_SkipReasons verifies that recordReactions
// sets the correct skip_reason for each reaction category (#449):
//   - non-🚀 reaction → "not_rocket_reaction"
//   - 🚀 from non-allowed user → "reactor_not_allowed"
//   - first 🚀 from allowed user → empty (this is the dispatch trigger)
//   - second 🚀 from allowed user → "duplicate_rocket"
func TestReadyRocketRunner_RecordReactions_SkipReasons(t *testing.T) {
	now := time.Now()
	env := newRocketTestEnv(t, []ghReaction{
		{ID: 1, Content: "heart", User: &commentUser{Login: "alice"}, CreatedAt: now},
		{ID: 2, Content: "rocket", User: &commentUser{Login: "stranger"}, CreatedAt: now},
		{ID: 3, Content: "rocket", User: &commentUser{Login: "alice"}, CreatedAt: now},
		{ID: 4, Content: "rocket", User: &commentUser{Login: "alice"}, CreatedAt: now},
	}, "# Title\n\nSome spec.")
	poster := &fakePoster{}
	r := newTestReadyRocketRunner(t, env, poster)

	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })
	rec := detectionevent.NewRecorder(ms)
	r.WithDetectionRecorder(rec)

	ctx := context.Background()
	require.NoError(t, r.Dispatch(ctx, readyRocketTestItem()))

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
