package bot

import (
	"fmt"
	"strconv"
	"strings"
)

// ThreadKey uniquely identifies a GitHub issue/PR thread within a repository.
// The bot uses ThreadKey as a stable handle for per-thread Claude sessions
// and worktrees in later sub-issues; here it just travels with each Item.
type ThreadKey struct {
	NameWithOwner string
	Number        int
}

// String returns a stable "owner/repo#N" representation suitable for log
// fields, filesystem paths, or session IDs.
func (k ThreadKey) String() string {
	return fmt.Sprintf("%s#%d", k.NameWithOwner, k.Number)
}

// parseThreadKey is the inverse of ThreadKey.String(). It is used by the
// daemon-startup self-heal pass which reads thread_key TEXT back out of
// SQLite and needs the structured form again to call ClearSession.
//
// The format is "<NameWithOwner>#<Number>" where NameWithOwner is itself
// "owner/repo" (so the splitting on '#' is unambiguous — '#' never appears
// in a GitHub login or repo name).
func parseThreadKey(s string) (ThreadKey, error) {
	owner, numStr, ok := strings.Cut(s, "#")
	if !ok {
		return ThreadKey{}, fmt.Errorf("thread_key missing '#': %q", s)
	}
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return ThreadKey{}, fmt.Errorf("thread_key number %q: %w", numStr, err)
	}
	if owner == "" {
		return ThreadKey{}, fmt.Errorf("thread_key empty NameWithOwner")
	}
	return ThreadKey{NameWithOwner: owner, Number: num}, nil
}

// Item is the bot poller's view of a Project v2 item. It is intentionally
// narrower than projects.Item: only fields the bot pipeline actually uses
// are kept, and the issue/PR coordinates are surfaced as a ThreadKey.
type Item struct {
	ProjectItemID  string
	URL            string
	Title          string
	StatusOptionID string
	Thread         ThreadKey
}
