package bot

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"symphony/internal/projects"
)

// PRParentResolver maps a PR to its parent Issue number (#37). Resolution
// order is "branch name first, closingIssuesReferences fallback":
//
//  1. The symphony runner creates worktrees on a `feat/issue-<N>-<hash>`
//     branch (see internal/runner/wt.go and the bot's own
//     internal/bot/worktree.go::backlogBranchName). Matching this name is
//     a static, zero-API-cost lookup; for any PR symphony itself raised
//     the answer is here.
//
//  2. For PRs raised by a human or a tool that didn't follow the symphony
//     convention (Dependabot, manual PRs that add `Closes #N`), we fall
//     back to GraphQL `closingIssuesReferences`.
//
// When neither source resolves a parent Issue, ResolveParentIssue returns
// (0, false, nil) — the caller MUST silent-skip per #37 ① (外部 PR).
type PRParentResolver struct {
	gql PRGraphQLClient
}

// PRGraphQLClient is the subset of *projects.Client the resolver depends
// on. Pulling it out keeps the bot package testable without a real GitHub
// endpoint and frees the resolver from caring whether the underlying
// client is genqlient-backed or hand-rolled.
type PRGraphQLClient interface {
	ResolvePullRequest(ctx context.Context, owner, name string, number int) (projects.PullRequestRef, error)
}

// NewPRParentResolver wires a resolver. gql is the projects-package
// GraphQL client (typically the same one driving FetchItems) and is
// allowed to be nil for tests that only exercise the branch-name path —
// in that case the closingIssuesReferences fallback is a no-op.
func NewPRParentResolver(gql PRGraphQLClient) *PRParentResolver {
	return &PRParentResolver{gql: gql}
}

// featIssueBranchPattern extracts the parent Issue number from
// `feat/issue-<N>-<hash>` and also the no-hash variant `feat/issue-<N>`
// since older symphony runs and manual branches sometimes drop the hash.
var featIssueBranchPattern = regexp.MustCompile(`^feat/issue-(\d+)(?:-[A-Za-z0-9]+)?$`)

// ParseParentIssueFromBranch returns the parent Issue number encoded in a
// symphony-convention branch name. The boolean is false when the branch
// does not match the convention; the caller should fall back to the
// closingIssuesReferences path before giving up.
//
// Exported so the poller can also parse a branch name it picks up from
// the comment payload (e.g. from a webhook in a future iteration)
// without going through the full resolver.
func ParseParentIssueFromBranch(branch string) (int, bool) {
	m := featIssueBranchPattern.FindStringSubmatch(branch)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ResolveParentIssue returns the parent Issue number for a PR, the
// resolution method used (for logging), and an error only on transport
// failure. A "PR has no parent" is signalled by (0, "", nil) — the
// caller logs at info and silent-skips.
//
// repoOwner / repoName come from the PR's NameWithOwner (split on '/').
func (r *PRParentResolver) ResolveParentIssue(ctx context.Context, repoOwner, repoName string, prNumber int) (issueNumber int, method string, err error) {
	if r.gql == nil {
		// No GraphQL client wired: only the branch-name path is reachable
		// and that requires a separate REST hit, which the test wiring
		// does not provide. Return "no parent" so the caller silent-skips.
		return 0, "", nil
	}
	ref, refErr := r.gql.ResolvePullRequest(ctx, repoOwner, repoName, prNumber)
	if refErr != nil {
		return 0, "", fmt.Errorf("resolve PR ref: %w", refErr)
	}

	if n, ok := ParseParentIssueFromBranch(ref.HeadRefName); ok {
		return n, "branch_name", nil
	}
	if len(ref.ClosingIssueNumbers) > 0 {
		// First entry is sufficient: symphony's convention is 1 PR ↔ 1
		// Issue, and multi-parent PRs (rare) would need an explicit user
		// decision that the bot cannot synthesize. Prefer the smallest
		// number for stability so the choice does not flap when GitHub
		// reorders the underlying nodes.
		smallest := ref.ClosingIssueNumbers[0]
		for _, n := range ref.ClosingIssueNumbers[1:] {
			if n < smallest {
				smallest = n
			}
		}
		return smallest, "closing_issues", nil
	}
	return 0, "", nil
}
