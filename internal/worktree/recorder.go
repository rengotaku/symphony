package worktree

import "symphony/internal/sysevent"

// globalRec is the package-level sysevent recorder wired at daemon boot via
// SetEventRecorder. nil is safe — all calls on a nil *sysevent.Recorder are
// no-ops, matching the sysevent.Recorder nil contract. CLI tools and unit
// tests that do not call SetEventRecorder operate without recording.
var globalRec *sysevent.Recorder

// SetEventRecorder wires the sysevent recorder for worktree lifecycle events.
// Call once at daemon boot before any worktree operation. Passing nil resets
// to the no-op state (useful in tests to restore the default after injection).
func SetEventRecorder(r *sysevent.Recorder) {
	globalRec = r
}
