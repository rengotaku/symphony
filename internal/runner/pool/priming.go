package pool

import "context"

// PrimingProvider supplies thread-context priming text the Manager passes
// to the Spawner on every Spawn (initial and respawn). #646: pool process
// boundaries (max-process-age rotation, mode-switch restart, idle-timeout
// eviction, crash respawn) otherwise drop the prior thread context held
// only in the dead process's session JSONL. Priming bakes a snapshot of
// recent thread state into --append-system-prompt at spawn time so the
// new process can answer "what did you say last time?" without having to
// re-fetch from GitHub on every turn.
//
// Production implementations live in the bot package (IssuePrimingProvider)
// because the formatting depends on the GitHub Issues / PR REST shape; the
// pool package only needs the narrow "string priming for a Key" contract.
//
// Errors are best-effort: the Manager logs and continues with an empty
// PrimingPrompt rather than blocking dispatch. Returning ("", nil) is the
// normal "nothing to prime yet" shape (e.g. a brand-new issue with no
// comments).
type PrimingProvider interface {
	Priming(ctx context.Context, key Key) (string, error)
}
