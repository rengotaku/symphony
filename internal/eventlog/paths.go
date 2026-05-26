// Package eventlog provides jsonl writers and readers for the event-sourcing
// streams (sys_events, bot_events) and worktree snapshots that issue #366
// moves off SQLite. The package wraps internal/persistlog for the underlying
// date-rolling file management and adds:
//
//   - category and sub-key resolution (so the daemon does not duplicate the
//     `<home>/.config/symphony/logs/...` layout in two places)
//   - thread_key sanitization for the bot_events sub-key (a `/` or `#` in a
//     GitHub repo name must not turn into a filesystem traversal)
//   - readers that scan jsonl files for sys_events / bot_events queries the
//     web API used to issue against SQLite
//   - one-shot SQLite → jsonl migrations gated by sentinel files (#382)
//
// Why a new package rather than methods on metrics.Store:
//
//	The store is large and SQLite-shaped. The jsonl path has no shared
//	internals with SQLite (no schema, no PRAGMA, no transactions). Keeping
//	them apart avoids accidental coupling and makes the planned future
//	deletion of the SQLite tables a small follow-up rather than a refactor
//	that touches every call site.
package eventlog

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Categories are the on-disk subdirectory names under LogsRoot. They are
// chosen for grep-ability in journals and tail commands; never rename
// without a one-shot relocation step.
const (
	CategorySysEvents         = "sys-events"
	CategoryBotEvents         = "bot-events"
	CategoryWorktreeSnapshots = "worktree-snapshots"
)

// LogsRoot returns the on-disk root under which eventlog categories live.
// Defaults to <home>/.config/symphony/logs so it sits next to metrics.db,
// matching the layout #154 already established for worktree-snapshots.jsonl.
//
// home is taken as a parameter (rather than read via os.UserHomeDir here)
// so tests can pin the location to t.TempDir() without env juggling.
func LogsRoot(home string) string {
	return filepath.Join(home, ".config", "symphony", "logs")
}

// invalidThreadKeyChar matches any byte that should be replaced by `-` in
// the on-disk bot_events sub-key. The whitelist is deliberately narrow —
// alphanumerics, `_`, and `-` — so a hostile repo name (URL path
// traversal, NUL, control bytes, even `..` sequences) cannot escape the
// bot-events subtree on platforms that may differ in their
// interpretation of `..` segments. Dots are intentionally excluded so a
// repo named `foo..bar` cannot sanitize to a `..` path component.
var invalidThreadKeyChar = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// SanitizeThreadKey converts a thread_key like `rengotaku/symphony#366`
// into the directory-safe form `rengotaku-symphony-366` used as the
// bot_events sub-key. Rules:
//
//  1. Any run of characters outside `[A-Za-z0-9._-]` collapses to a
//     single `-` so `owner/repo#42` and `owner//repo##42` produce the
//     same filename.
//  2. Leading and trailing `-` are trimmed so the result never looks
//     like a hidden file or a flag.
//  3. An empty input or an input that sanitizes to "" returns
//     "_unknown" rather than the empty string — an empty sub-key would
//     promote the file to the parent directory, mixing per-thread
//     records with the bot-events category root.
func SanitizeThreadKey(key string) string {
	if key == "" {
		return "_unknown"
	}
	cleaned := invalidThreadKeyChar.ReplaceAllString(key, "-")
	cleaned = strings.Trim(cleaned, "-")
	if cleaned == "" {
		return "_unknown"
	}
	return cleaned
}
