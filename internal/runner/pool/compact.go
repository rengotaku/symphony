package pool

import (
	"encoding/json"
)

// CompactState is the lifecycle position of the compact gate for one pool
// process. PoolManager (#220) transitions through these:
//
//	Idle ──ShouldCompact==true──▶ Pending ──compact injected──▶ InProgress
//	  ▲                                                              │
//	  └──────────── MarkDone (counter reset) ──────────────────────────┘
type CompactState int

const (
	CompactStateIdle CompactState = iota
	CompactStatePending
	CompactStateInProgress
)

// String implements fmt.Stringer so the state is readable in logs without
// callers needing to switch on the int.
func (s CompactState) String() string {
	switch s {
	case CompactStateIdle:
		return "idle"
	case CompactStatePending:
		return "pending"
	case CompactStateInProgress:
		return "in_progress"
	default:
		return "unknown"
	}
}

// CompactGate combines a TokenCounter with the threshold + current state.
// One CompactGate exists per (issue_number, phase) pool process.
type CompactGate struct {
	// Threshold is the cumulative ContextSize at or above which
	// ShouldCompact returns true. Sourced from
	// SYMPHONY_POOL_RESTART_THRESHOLD_TOKENS (default 150_000). Set to 0
	// or negative to disable compaction entirely.
	Threshold int64

	// Counter tracks the cumulative usage. Owned by the gate, but exposed
	// so the caller (PoolManager) can feed metrics.ClaudeUsage into Update
	// after each turn's result event.
	Counter *TokenCounter

	// State is the current lifecycle position. Mutated only through the
	// Mark* methods so callers do not depend on the concrete int value.
	State CompactState
}

// NewCompactGate constructs a gate with a fresh counter and Idle state.
func NewCompactGate(threshold int64) *CompactGate {
	return &CompactGate{
		Threshold: threshold,
		Counter:   &TokenCounter{},
		State:     CompactStateIdle,
	}
}

// ShouldCompact reports whether the cumulative context size has reached or
// exceeded the threshold AND the gate is currently Idle. We gate on Idle to
// avoid re-firing while a compact is already pending/in-flight — once
// MarkDone resets the counter, the next over-threshold turn re-arms it.
//
// A non-positive Threshold disables compaction (returns false).
func (g *CompactGate) ShouldCompact() bool {
	if g.Threshold <= 0 {
		return false
	}
	if g.State != CompactStateIdle {
		return false
	}
	return g.Counter.ContextSize() >= g.Threshold
}

// MarkPending records that the gate has decided to compact but the
// directive has not yet been written to stdin. This is the state PoolManager
// (#220) uses while it queues the directive behind any in-flight turn.
func (g *CompactGate) MarkPending() {
	g.State = CompactStatePending
}

// MarkInProgress records that the `/compact` directive has been written to
// stdin and we are now awaiting the special result event (num_turns==0,
// stop_reason==null).
func (g *CompactGate) MarkInProgress() {
	g.State = CompactStateInProgress
}

// MarkDone resets the counter and returns the gate to Idle. Called after
// IsCompactResult matches the result event. The counter reset is what
// prevents an infinite compact loop — without it, every subsequent
// ShouldCompact check would fire again immediately.
func (g *CompactGate) MarkDone() {
	g.Counter.Reset()
	g.State = CompactStateIdle
}

// CompactDirective returns the JSON line PoolManager should write to the
// claude process's stdin to invoke `/compact`. The shape was verified by
// the PoC in scripts/poc-bwrap-pool-restart (see #227):
//
//	{"type":"user","message":{"role":"user","content":"/compact"}}
//
// followed by a single '\n'. We construct it via encoding/json so any
// future schema drift is caught by the type system rather than a hand-
// rolled string literal.
func CompactDirective() []byte {
	payload := struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}{Type: "user"}
	payload.Message.Role = "user"
	payload.Message.Content = "/compact"
	// json.Marshal cannot fail for this fully-static type; ignore the error.
	b, _ := json.Marshal(payload)
	return append(b, '\n')
}

// compactResultEvent mirrors the subset of the stream-json `result` event
// we need to identify a compact completion. The PoC observed
// num_turns==0 and stop_reason==null on the compact-invoke turn (regular
// turns report num_turns>=1 and a non-null stop_reason).
type compactResultEvent struct {
	Type       string          `json:"type"`
	NumTurns   *int            `json:"num_turns"`
	StopReason json.RawMessage `json:"stop_reason"`
}

// IsCompactResult reports whether raw is a stream-json result event emitted
// in response to a `/compact` directive. It is used by PoolManager to drive
// the InProgress→Idle transition (via MarkDone).
//
// Acceptance criteria, derived from the PoC (#227):
//
//   - type == "result"
//   - num_turns is present and equal to 0
//   - stop_reason is the JSON literal null (not missing, not a string)
//
// Regular turns differ in at least the num_turns field, so this combination
// is unambiguous.
func IsCompactResult(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var ev compactResultEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return false
	}
	if ev.Type != "result" {
		return false
	}
	if ev.NumTurns == nil || *ev.NumTurns != 0 {
		return false
	}
	// json.RawMessage for an explicit null is the 4-byte literal "null".
	// A missing key would leave RawMessage as a zero-length slice.
	if string(ev.StopReason) != "null" {
		return false
	}
	return true
}
