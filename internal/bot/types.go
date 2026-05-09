package bot

import "fmt"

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

// Item is the bot poller's view of a Project v2 item. It is intentionally
// narrower than projects.Item: only fields the bot pipeline actually uses
// are kept, and the issue/PR coordinates are surfaced as a ThreadKey.
type Item struct {
	ProjectItemID  string
	URL            string
	Title          string
	StatusOptionID string
	Thread         ThreadKey
	// Labels carries the underlying Issue's labels so the poller can apply
	// the #29 engagement-label opt-in filter without a second round-trip.
	Labels []string
}
