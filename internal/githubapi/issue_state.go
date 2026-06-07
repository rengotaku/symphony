package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"symphony/internal/runner/ghclient"
)

// IssueState represents the lifecycle state of a GitHub issue.
type IssueState int

const (
	// IssueOpen means the issue is open.
	IssueOpen IssueState = iota
	// IssueClosed means the issue is closed.
	IssueClosed
)

// String returns a human-readable representation of IssueState.
func (s IssueState) String() string {
	switch s {
	case IssueOpen:
		return "Open"
	case IssueClosed:
		return "Closed"
	default:
		return fmt.Sprintf("IssueState(%d)", int(s))
	}
}

// IssueRef identifies a GitHub issue.
type IssueRef struct {
	Owner  string
	Repo   string
	Number int
}

// IssueStateClient retrieves issue state from the GitHub API.
// Implementations must be safe for concurrent use.
type IssueStateClient interface {
	// GetIssueState returns the state of a single issue.
	// Returns ErrPRNotFound if the issue does not exist (404).
	// Returns *ErrRateLimited if the API rate limit is exceeded.
	GetIssueState(ctx context.Context, owner, repo string, number int) (IssueState, error)

	// GetIssueStates returns the state of multiple issues. Duplicate refs are
	// de-duplicated before calling the API. A single failure does not abort the
	// batch; the returned error collects all individual failures via errors.Join.
	GetIssueStates(ctx context.Context, refs []IssueRef) (map[IssueRef]IssueState, error)
}

// ghIssueStateClient implements IssueStateClient using the gh CLI via ghclient.
type ghIssueStateClient struct {
	gh          ghAPIRunner
	concurrency int
}

// NewGHIssueStateClient returns an IssueStateClient backed by the given ghclient.Client.
func NewGHIssueStateClient(gh *ghclient.Client) IssueStateClient {
	return &ghIssueStateClient{gh: gh, concurrency: defaultConcurrency}
}

// issueResponse is the JSON shape returned by `gh api … --jq '{state}'`.
type issueResponse struct {
	State string `json:"state"`
}

// GetIssueState calls `gh api repos/{owner}/{repo}/issues/{number}` and maps
// the response to IssueOpen / IssueClosed.
func (c *ghIssueStateClient) GetIssueState(ctx context.Context, owner, repo string, number int) (IssueState, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/issues/%d", owner, repo, number)
	out, err := c.gh.Output(ctx, "api", endpoint, "--jq", "{state: .state}")
	if err != nil {
		return 0, classifyGHError(err)
	}
	return parseGHIssueResponse(out)
}

// GetIssueStates calls GetIssueState for each unique IssueRef, respecting concurrency limits.
func (c *ghIssueStateClient) GetIssueStates(ctx context.Context, refs []IssueRef) (map[IssueRef]IssueState, error) {
	unique := dedupIssueRefs(refs)

	type result struct {
		ref   IssueRef
		state IssueState
		err   error
	}

	results := make(chan result, len(unique))
	sem := make(chan struct{}, c.concurrency)

	var wg sync.WaitGroup
	for _, ref := range unique {
		if ctx.Err() != nil {
			break
		}

		wg.Add(1)
		ref := ref
		go func() {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- result{ref: ref, err: ctx.Err()}
				return
			}
			defer func() { <-sem }()

			state, err := c.GetIssueState(ctx, ref.Owner, ref.Repo, ref.Number)
			results <- result{ref: ref, state: state, err: err}
		}()
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	states := make(map[IssueRef]IssueState, len(unique))
	var errs []error
	for r := range results {
		if r.err != nil {
			errs = append(errs, fmt.Errorf("%s/%s#%d: %w", r.ref.Owner, r.ref.Repo, r.ref.Number, r.err))
			continue
		}
		states[r.ref] = r.state
	}

	return states, errors.Join(errs...)
}

// dedupIssueRefs returns a slice with duplicate IssueRefs removed.
func dedupIssueRefs(refs []IssueRef) []IssueRef {
	seen := make(map[IssueRef]struct{}, len(refs))
	out := make([]IssueRef, 0, len(refs))
	for _, r := range refs {
		if _, ok := seen[r]; !ok {
			seen[r] = struct{}{}
			out = append(out, r)
		}
	}
	return out
}

// parseGHIssueResponse decodes the jq output and maps it to IssueState.
func parseGHIssueResponse(out []byte) (IssueState, error) {
	var resp issueResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return 0, fmt.Errorf("parsing gh api response: %w", err)
	}
	switch strings.ToLower(resp.State) {
	case "closed":
		return IssueClosed, nil
	default:
		return IssueOpen, nil
	}
}
