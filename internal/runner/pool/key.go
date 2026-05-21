package pool

import "fmt"

// Phase identifies which long-running pool process a (owner, repo, issue_number)
// is mapped to. Two pools exist per issue at most: one for the QA flow
// (Backlog → Discussion → Ready, paired with wtA + snA) and one for the
// review flow (In progress → In review → close, paired with wtB + snB).
// The impl phase is intentionally not represented here — it runs as a single
// autonomous spawn and never benefits from a long-running pool (#216 Decision
// Log #1).
type Phase uint8

const (
	// PhaseQA is the long-running pool process for the Discussion flow.
	// Worktree is wtA, sticky session is snA.
	PhaseQA Phase = iota + 1
	// PhaseReview is the long-running pool process for the review flow.
	// Worktree is wtB, sticky session is snB.
	PhaseReview
)

// String implements fmt.Stringer for log/test readability.
func (p Phase) String() string {
	switch p {
	case PhaseQA:
		return "qa"
	case PhaseReview:
		return "review"
	default:
		return "unknown"
	}
}

// Key is the identity of a pool. Two pools are equal iff all four fields
// match exactly. Used as a map key by PoolManager.
//
// Owner / Repo are kept separate (rather than a single "owner/repo" string)
// because callers — symphony poller, worktree resolver, GitHub API client —
// already pass them apart and the boundary is more explicit when grouped this
// way. The pool design (#216 Decision Log #1) gates on (issue_number, phase);
// the owner/repo pair is carried so the same PoolManager can serve multiple
// repositories without key collisions.
type Key struct {
	Owner       string
	Repo        string
	IssueNumber int
	Phase       Phase
}

// String renders the key in a form suitable for log fields and metric
// labels: "owner/repo#123/qa". Stable enough that grepping logs for a
// specific pool is straightforward.
func (k Key) String() string {
	return fmt.Sprintf("%s/%s#%d/%s", k.Owner, k.Repo, k.IssueNumber, k.Phase)
}
