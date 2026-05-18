package bot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// TestEventRecorder_RecordStatusTransition_FormatsFriendlyBody verifies the
// adapter that satisfies symphony.EventLogger: the body is built from the
// human-readable status labels so the Issues timeline never shows the
// 8-char option IDs (#167).
func TestEventRecorder_RecordStatusTransition_FormatsFriendlyBody(t *testing.T) {
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })

	rec := NewEventRecorder(ms)
	require.NotNil(t, rec)

	ctx := context.Background()
	// 61e5a76f = Ready, 9df55632 = In progress.
	rec.RecordStatusTransition(ctx, "rengotaku/symphony", 153, "61e5a76f", "9df55632")

	events, err := ms.ListBotEvents(ctx, "rengotaku/symphony#153", 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "status.transition", events[0].Event)
	assert.Equal(t, "system", events[0].Actor)
	assert.Equal(t, "Ready → In progress", events[0].Body)
}

// TestEventRecorder_RecordStatusTransition_DropsInvalidKeys guards the
// caller-side ThreadKey assembly: when symphony.Poller hands us a draft
// issue / non-issue row with no repo/number we must not write a junk
// thread_key like "/#0" into bot_events.
func TestEventRecorder_RecordStatusTransition_DropsInvalidKeys(t *testing.T) {
	ms, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ms.Close() })

	rec := NewEventRecorder(ms)
	ctx := context.Background()

	rec.RecordStatusTransition(ctx, "", 153, "61e5a76f", "9df55632")
	rec.RecordStatusTransition(ctx, "rengotaku/symphony", 0, "61e5a76f", "9df55632")
	rec.RecordStatusTransition(ctx, "rengotaku/symphony", -1, "61e5a76f", "9df55632")

	var (
		nilRec *EventRecorder
	)
	// Nil receiver must not panic — the daemon passes a nil recorder when
	// metrics is disabled and the wiring must stay forgiving.
	nilRec.RecordStatusTransition(ctx, "rengotaku/symphony", 1, "a", "b")

	events, err := ms.ListBotEvents(ctx, "rengotaku/symphony#0", 10)
	require.NoError(t, err)
	assert.Empty(t, events)
}
