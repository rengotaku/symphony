package pool

import (
	"bytes"
	"testing"

	"symphony/internal/metrics"
)

func TestCompactGate_ShouldCompact_BelowThreshold(t *testing.T) {
	g := NewCompactGate(150_000)
	g.Counter.Update(metrics.ClaudeUsage{
		InputTokens:              6,
		CacheReadInputTokens:     50_000,
		CacheCreationInputTokens: 1_000,
	})
	if g.ShouldCompact() {
		t.Errorf("ShouldCompact = true; want false (context %d < threshold %d)",
			g.Counter.ContextSize(), g.Threshold)
	}
}

func TestCompactGate_ShouldCompact_AtThreshold(t *testing.T) {
	g := NewCompactGate(150_000)
	// Cumulative context exactly hits threshold.
	g.Counter.Update(metrics.ClaudeUsage{
		InputTokens:              0,
		CacheReadInputTokens:     100_000,
		CacheCreationInputTokens: 50_000,
	})
	if !g.ShouldCompact() {
		t.Errorf("ShouldCompact = false; want true (context %d >= threshold %d)",
			g.Counter.ContextSize(), g.Threshold)
	}
}

func TestCompactGate_ShouldCompact_AboveThreshold(t *testing.T) {
	g := NewCompactGate(150_000)
	g.Counter.Update(metrics.ClaudeUsage{
		InputTokens:              100,
		CacheReadInputTokens:     150_000,
		CacheCreationInputTokens: 1_000,
	})
	if !g.ShouldCompact() {
		t.Errorf("ShouldCompact = false; want true")
	}
}

func TestCompactGate_ShouldCompact_DisabledThreshold(t *testing.T) {
	g := NewCompactGate(0)
	g.Counter.Update(metrics.ClaudeUsage{
		InputTokens:              1_000_000,
		CacheReadInputTokens:     1_000_000,
		CacheCreationInputTokens: 1_000_000,
	})
	if g.ShouldCompact() {
		t.Errorf("ShouldCompact = true with threshold=0; want false (disabled)")
	}
}

func TestCompactGate_ShouldCompact_NotIdle(t *testing.T) {
	g := NewCompactGate(100)
	g.Counter.Update(metrics.ClaudeUsage{InputTokens: 1_000})
	g.MarkPending()
	if g.ShouldCompact() {
		t.Errorf("ShouldCompact = true while Pending; want false")
	}
	g.MarkInProgress()
	if g.ShouldCompact() {
		t.Errorf("ShouldCompact = true while InProgress; want false")
	}
}

func TestCompactGate_StateTransitions(t *testing.T) {
	g := NewCompactGate(100)
	if g.State != CompactStateIdle {
		t.Fatalf("initial state = %s, want idle", g.State)
	}

	g.Counter.Update(metrics.ClaudeUsage{InputTokens: 200})
	if !g.ShouldCompact() {
		t.Fatalf("ShouldCompact = false; expected fire")
	}

	g.MarkPending()
	if g.State != CompactStatePending {
		t.Errorf("after MarkPending: state = %s, want pending", g.State)
	}

	g.MarkInProgress()
	if g.State != CompactStateInProgress {
		t.Errorf("after MarkInProgress: state = %s, want in_progress", g.State)
	}

	g.MarkDone()
	if g.State != CompactStateIdle {
		t.Errorf("after MarkDone: state = %s, want idle", g.State)
	}
	if g.Counter.ContextSize() != 0 {
		t.Errorf("after MarkDone: ContextSize = %d, want 0 (counter reset)",
			g.Counter.ContextSize())
	}
	if g.Counter.TurnCount != 0 {
		t.Errorf("after MarkDone: TurnCount = %d, want 0", g.Counter.TurnCount)
	}
}

func TestCompactGate_MarkDone_BreaksReFireLoop(t *testing.T) {
	// After MarkDone, ShouldCompact must be false until *new* turns push
	// the counter back over threshold. Without the counter reset we would
	// loop infinitely on every subsequent stream-json event.
	g := NewCompactGate(100)
	g.Counter.Update(metrics.ClaudeUsage{InputTokens: 200})
	g.MarkPending()
	g.MarkInProgress()
	g.MarkDone()
	if g.ShouldCompact() {
		t.Errorf("ShouldCompact = true after MarkDone; would re-fire infinitely")
	}
}

func TestCompactDirective_MatchesPoCPayload(t *testing.T) {
	// Byte-equality check against the exact payload the PoC verified.
	// Schema drift here would silently break the in-process compact flow.
	want := []byte(`{"type":"user","message":{"role":"user","content":"/compact"}}` + "\n")
	got := CompactDirective()
	if !bytes.Equal(got, want) {
		t.Errorf("CompactDirective() = %q\n         want = %q", got, want)
	}
}

func TestIsCompactResult_CompactCompletion(t *testing.T) {
	// Mirrors the result event observed in the PoC for the /compact turn:
	// num_turns=0, stop_reason=null, subtype=success. Other fields are
	// present in the real payload but irrelevant to the decision.
	raw := []byte(`{
		"type": "result",
		"subtype": "success",
		"is_error": false,
		"duration_ms": 24741,
		"num_turns": 0,
		"stop_reason": null,
		"session_id": "41e5f904-7983-43bf-ba3c-8562aabd6ba0",
		"total_cost_usd": 0.246846
	}`)
	if !IsCompactResult(raw) {
		t.Errorf("IsCompactResult = false; want true for compact-completion event")
	}
}

func TestIsCompactResult_RegularTurn(t *testing.T) {
	// Regular turn: num_turns>=1, stop_reason="end_turn". Must NOT match.
	raw := []byte(`{
		"type": "result",
		"subtype": "success",
		"num_turns": 1,
		"stop_reason": "end_turn",
		"session_id": "41e5f904"
	}`)
	if IsCompactResult(raw) {
		t.Errorf("IsCompactResult = true; want false for regular result event")
	}
}

func TestIsCompactResult_NonResultEvent(t *testing.T) {
	// Other stream-json events (assistant, user, system) should never
	// match even if they coincidentally have num_turns:0.
	cases := map[string]string{
		"assistant": `{"type":"assistant","num_turns":0,"stop_reason":null}`,
		"system":    `{"type":"system","subtype":"init"}`,
		"user":      `{"type":"user","message":{"role":"user","content":"hi"}}`,
	}
	for name, raw := range cases {
		if IsCompactResult([]byte(raw)) {
			t.Errorf("IsCompactResult(%s) = true; want false", name)
		}
	}
}

func TestIsCompactResult_MissingNumTurns(t *testing.T) {
	raw := []byte(`{"type":"result","stop_reason":null}`)
	if IsCompactResult(raw) {
		t.Errorf("IsCompactResult = true with missing num_turns; want false")
	}
}

func TestIsCompactResult_NonNullStopReason(t *testing.T) {
	// num_turns=0 but stop_reason is a string — should not match (we want
	// the precise compact-completion signature).
	raw := []byte(`{"type":"result","num_turns":0,"stop_reason":"end_turn"}`)
	if IsCompactResult(raw) {
		t.Errorf("IsCompactResult = true with non-null stop_reason; want false")
	}
}

func TestIsCompactResult_EmptyOrInvalid(t *testing.T) {
	if IsCompactResult(nil) {
		t.Errorf("IsCompactResult(nil) = true; want false")
	}
	if IsCompactResult([]byte("")) {
		t.Errorf("IsCompactResult(empty) = true; want false")
	}
	if IsCompactResult([]byte("not json")) {
		t.Errorf("IsCompactResult(garbage) = true; want false")
	}
}
