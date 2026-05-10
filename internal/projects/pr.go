package projects

import (
	"context"
	"fmt"

	"github.com/Khan/genqlient/graphql"
)

// PullRequestRef carries the fields needed to map a PR back to its parent
// Issue. HeadRefName is the source branch name (`feat/issue-<N>-<hash>`
// for symphony-created PRs). ClosingIssueNumbers is the list of Issue
// numbers the PR will close on merge — symphony populates this via the
// usual `Closes #N` / `Fixes #N` keywords in the PR body or first commit.
//
// Both fields are best-effort: a PR with neither field populated is
// "external" from symphony's perspective and should be silent-skipped by
// the bot (#37 ① 外部 PR).
type PullRequestRef struct {
	HeadRefName         string
	ClosingIssueNumbers []int
}

// resolvePullRequestQuery is the raw GraphQL the bot uses to map a PR to
// its parent Issue. It is intentionally NOT routed through genqlient: the
// existing queries.graphql is scoped to ProjectV2 reads, and regenerating
// the whole file to add one query would balloon generated.go without
// any user-facing benefit.
const resolvePullRequestQuery = `
query SymphonyResolvePullRequest($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      headRefName
      closingIssuesReferences(first: 10) {
        nodes {
          number
        }
      }
    }
  }
}`

// resolvePullRequestVariables matches the variables block of the query
// above. Public-API consumers should not depend on this layout.
type resolvePullRequestVariables struct {
	Owner  string `json:"owner"`
	Name   string `json:"name"`
	Number int    `json:"number"`
}

// resolvePullRequestResponse is the decoded shape returned by the GraphQL
// endpoint. Each nested struct guards against the API returning null at a
// level we are about to dereference.
type resolvePullRequestResponse struct {
	Repository struct {
		PullRequest struct {
			HeadRefName             string `json:"headRefName"`
			ClosingIssuesReferences struct {
				Nodes []struct {
					Number int `json:"number"`
				} `json:"nodes"`
			} `json:"closingIssuesReferences"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

// ResolvePullRequest returns the head branch name and the list of Issue
// numbers the PR will close on merge. owner/name come from the repo's
// "owner/name" coordinates; number is the PR number.
//
// A non-existent PR (404 / null repository) surfaces as an error from
// MakeRequest. A PR that exists but has neither a `feat/issue-...` branch
// nor a `Closes #N` reference returns a PullRequestRef with both fields
// empty — that is a successful query, the caller decides what to do.
func (c *Client) ResolvePullRequest(ctx context.Context, owner, name string, number int) (PullRequestRef, error) {
	req := &graphql.Request{
		OpName: "SymphonyResolvePullRequest",
		Query:  resolvePullRequestQuery,
		Variables: resolvePullRequestVariables{
			Owner:  owner,
			Name:   name,
			Number: number,
		},
	}
	var raw resolvePullRequestResponse
	resp := &graphql.Response{Data: &raw}
	if err := c.gql.MakeRequest(ctx, req, resp); err != nil {
		return PullRequestRef{}, fmt.Errorf("resolve PR %s/%s#%d: %w", owner, name, number, err)
	}
	out := PullRequestRef{HeadRefName: raw.Repository.PullRequest.HeadRefName}
	for _, n := range raw.Repository.PullRequest.ClosingIssuesReferences.Nodes {
		if n.Number > 0 {
			out.ClosingIssueNumbers = append(out.ClosingIssueNumbers, n.Number)
		}
	}
	return out, nil
}
