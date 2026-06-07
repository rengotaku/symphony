package pool

import (
	"context"
	"time"
)

// Turn is a single user message enqueued against a pool. It contains the
// prompt body plus any per-turn metadata the spawn implementation needs.
//
// Result-channel-based delivery: the caller blocks on ResultCh until the
// pool's worker goroutine writes a Result (or the context expires). The
// channel is buffered with cap 1 so the worker never blocks on a slow
// reader — once Result is published, the worker is free to pick the next
// turn from the pool queue.
type Turn struct {
	// Prompt is the user message body that gets injected into the claude
	// process's stdin as the content of a stream-json `user` event.
	Prompt string

	// ResultCh receives exactly one Result when the turn completes. Closed
	// by the worker after the write, so a select on it is safe.
	ResultCh chan Result
}

// ErrorStage constants identify which phase of the fallback pipeline failed.
// They are set on Result.ErrorStage by the FallbackFunc and used by callers
// to distinguish failure origins without parsing error messages. See #363.
const (
	ErrorStageTokenMint       = "token_mint"
	ErrorStageWorktreeResolve = "worktree_resolve"
	ErrorStageSessionAcquire  = "session_acquire"
	ErrorStageRunner          = "runner"
)

// Result is the outcome of a single turn. Either Err is non-nil (the turn
// failed: spawn error, stdin write error, timeout, pool destroyed mid-turn)
// or the response fields are populated.
//
// We deliberately don't model "partial success" — if the worker observed a
// result event with is_error=true we surface that via Err so the caller does
// not have to inspect two paths.
type Result struct {
	// AssistantText is the final assistant message text concatenated from
	// the stream-json `assistant` events of this turn.
	AssistantText string

	// RawResult is the raw `result` event bytes. Useful for callers that
	// want to inspect usage / cost / session_id without our wrapper
	// re-parsing.
	RawResult []byte

	// Err is non-nil iff the turn failed. The caller should treat any
	// non-nil Err as terminal for that turn (no partial fields populated).
	Err error

	// IsAuth401 is true when the pool process returned a stream-json result
	// event with is_error=true and api_error_status=401 — indicating that
	// the Claude Code OAuth access token expired inside the sandbox. The
	// dispatcher uses this to route to the fallback path rather than posting
	// the raw authentication error text to GitHub. See #280.
	IsAuth401 bool

	// ErrorStage, when non-empty, identifies which phase of the fallback
	// pipeline produced Err. Set by FallbackFunc implementations so callers
	// can distinguish e.g. "worktree_resolve" from "runner" failures without
	// inspecting error messages. Empty on pool-path results. See #363.
	ErrorStage string

	// IsSessionLimit is true when the pool process returned a stream-json
	// result event with is_error=true that indicates a Claude session
	// context-length or turn-count limit (subtype=error_max_turns or
	// matching result text). The dispatcher uses this to skip recordTurn:
	// Claude did no useful work and the turn must not consume the per-window
	// quota. See #457 and parent #445.
	IsSessionLimit bool
}

// Process is the long-running bwrap+claude handle owned by a Pool. The
// interface is intentionally narrow so unit tests can drive PoolManager
// with a fake Process that records turns and synthesises results without
// any sub-process.
type Process interface {
	// SendTurn writes a user message to the process's stdin, waits for the
	// matching result event, and returns it. The implementation must be
	// safe to call from a single goroutine (the per-Pool worker). Concurrent
	// calls are not supported — the pool serializes turns.
	//
	// ctx cancellation aborts the wait (not the underlying claude turn —
	// claude does not have a cancellation primitive; the worker will discard
	// the late result if it ever arrives).
	SendTurn(ctx context.Context, turn Turn) Result

	// Close requests graceful shutdown: SIGTERM is sent and we wait up to
	// grace for the process to exit. If grace expires while still alive,
	// SIGKILL is sent and we wait again.
	//
	// PoC #229 confirmed claude internally waits for the SessionEnd hook
	// to complete before exiting on SIGTERM, so a successful Close (no
	// SIGKILL fallback) implies the hook ran. Implementations should report
	// whether SIGKILL was used so the caller can warn-log + metric.
	Close(ctx context.Context, grace time.Duration) CloseReport

	// Alive reports whether the process is still running. Used by the
	// PoolManager idle goroutine for health checks before reusing a pool.
	Alive() bool

	// SessionID returns the claude session UUID captured from the first
	// stream-json event. Empty before any event has arrived. Used by the
	// issue-close handler to --resume the session for context doc summarization.
	SessionID() string

	// WorktreePath returns the host filesystem path of the worktree this
	// process was started in. Set at spawn time and immutable. Used by the
	// issue-close handler to set cmd.Dir for claude --resume so the session
	// JSONL under ~/.claude/projects/<worktree-encoded>/ is found correctly.
	WorktreePath() string
}

// CloseReport captures the outcome of Process.Close so the caller (Pool)
// can distinguish "graceful exit, SessionEnd ran" from "SIGKILL fallback,
// SessionEnd skipped" without inspecting exit codes directly.
type CloseReport struct {
	// ForcedKill is true iff grace expired and SIGKILL was sent. When true,
	// the SessionEnd hook did not run (PoC #229 confirmed SIGKILL bypasses
	// the hook).
	ForcedKill bool

	// ExitCode is the process exit code from os/exec. Negative on signal
	// (-15 for SIGTERM, -9 for SIGKILL). Provided for log context, not for
	// callers to switch on.
	ExitCode int

	// Err is any I/O error encountered while waiting for exit. nil on a
	// clean shutdown (signaled or graceful).
	Err error
}

// SpawnHints carries optional per-spawn context the Manager passes to the
// Spawner. All fields are zero-valued by default; a Spawner that ignores
// hints behaves identically to a pre-hints implementation.
//
// #646: PrimingPrompt is the "thread context" injection point. The Manager
// computes it via PrimingProvider before each Spawn so a freshly-spawned
// pool process can be primed with prior thread state (recent comments,
// issue body) and not lose continuity across pool process boundaries.
type SpawnHints struct {
	// PrimingPrompt is text the Spawner should fold into the new process's
	// system prompt (e.g. --append-system-prompt for the bwrap+claude
	// spawner) so the long-running process holds prior thread context from
	// turn 1. Empty string means "no priming"; the Spawner must treat that
	// as a no-op, identical to the pre-#646 default. (#646)
	PrimingPrompt string
}

// Spawner constructs a new Process for a given pool key. PoolManager calls
// it on the first GetOrWarm for a key (or after a Destroy + GetOrWarm
// cycle). Implementations are responsible for resolving the worktree path,
// sticky session id, and bwrap mount layout for the (owner, repo, issue,
// phase) tuple.
//
// hints carries optional per-spawn context (e.g. priming text from #646).
// A Spawner that ignores hints behaves identically to a pre-hints
// implementation; the Manager fills hints best-effort and never blocks
// dispatch on a hint-build failure.
//
// The real implementation (bwrap + claude long-running with stream-json
// I/O) is wired in #221 / dispatch integration PR. Unit tests in this
// package use a fake Spawner.
type Spawner interface {
	Spawn(ctx context.Context, key Key, hints SpawnHints) (Process, error)
}
