// Package githubapi provides GitHub API client wrappers for use by the
// GC scanner (sub-issue A). The PRStateClient interface allows callers to
// determine whether a PR is Open, Closed, or Merged without writing back
// to any persistent store (Decision Log #6: API 都度照会).
//
// Usage by sub-issue A (GC scanner):
//
//	client := githubapi.NewGHPRStateClient(ghclientInstance)
//	state, err := client.GetPRState(ctx, "owner", "repo", 123)
//	if errors.Is(err, githubapi.ErrPRNotFound) { ... }
//	if errors.Is(err, githubapi.ErrRateLimitedSentinel) { ... }
//	var rl *githubapi.ErrRateLimited
//	if errors.As(err, &rl) { /* use rl.RetryAfter */ }
package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"symphony/internal/runner/ghclient"
)

// PRState represents the lifecycle state of a GitHub pull request.
type PRState int

const (
	// Open means the PR is open and not yet merged.
	Open PRState = iota
	// Closed means the PR was closed without merging.
	Closed
	// Merged means the PR was merged.
	Merged
)

// String returns a human-readable representation of PRState.
func (s PRState) String() string {
	switch s {
	case Open:
		return "Open"
	case Closed:
		return "Closed"
	case Merged:
		return "Merged"
	default:
		return fmt.Sprintf("PRState(%d)", int(s))
	}
}

// PRRef identifies a GitHub pull request.
type PRRef struct {
	Owner  string
	Repo   string
	Number int
}

// PRStateClient retrieves PR state from the GitHub API.
// Implementations must be safe for concurrent use.
type PRStateClient interface {
	// GetPRState returns the state of a single PR.
	// Returns ErrPRNotFound if the PR does not exist (404).
	// Returns *ErrRateLimited if the API rate limit is exceeded (403 + rate-limit header).
	// Returns *APIError for other non-2xx responses.
	GetPRState(ctx context.Context, owner, repo string, number int) (PRState, error)

	// GetPRStates returns the state of multiple PRs. Duplicate refs in the
	// input slice are de-duplicated before calling the API. A single item
	// failure does not abort the batch; the returned error collects all
	// individual failures via errors.Join.
	GetPRStates(ctx context.Context, refs []PRRef) (map[PRRef]PRState, error)
}

// ErrPRNotFound is returned when the GitHub API responds with 404.
// The GC scanner may treat this as "PR no longer exists — eligible for GC".
var ErrPRNotFound = errors.New("PR not found")

// ErrRateLimited is returned when the GitHub API responds with 403 and a
// rate-limit header. Retry / skip logic is the caller's responsibility.
type ErrRateLimited struct {
	// RetryAfter is the earliest time the caller may retry. Zero value when
	// the header is absent or cannot be parsed.
	RetryAfter time.Time
}

func (e *ErrRateLimited) Error() string {
	if e.RetryAfter.IsZero() {
		return "GitHub API rate limit exceeded"
	}
	return fmt.Sprintf("GitHub API rate limit exceeded; retry after %s", e.RetryAfter.Format(time.RFC3339))
}

// Is allows errors.Is(err, ErrRateLimitedSentinel) matching.
// Callers may also use errors.As to retrieve RetryAfter.
func (e *ErrRateLimited) Is(target error) bool {
	_, ok := target.(*ErrRateLimited)
	return ok
}

// ErrRateLimitedSentinel is a zero-value sentinel for errors.Is checks.
var ErrRateLimitedSentinel = &ErrRateLimited{}

// APIError represents a non-200 GitHub API response that is not 404 or
// a rate-limit 403. StatusCode holds the HTTP status code from stderr.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GitHub API error %d: %s", e.StatusCode, e.Message)
}

// ghAPIRunner is the minimal interface of ghclient.Client needed here,
// extracted so tests can inject a fake without running a real gh binary.
type ghAPIRunner interface {
	Output(ctx context.Context, args ...string) ([]byte, error)
}

// ghCLIError is the minimal interface for classifying gh CLI exit errors.
// *exec.ExitError is wrapped via execExitErrAdapter; tests use fakes.
type ghCLIError interface {
	error
	ExitCode() int
	StderrMsg() string
}

// execExitErrAdapter adapts *exec.ExitError to ghCLIError.
type execExitErrAdapter struct{ *exec.ExitError }

func (a execExitErrAdapter) StderrMsg() string { return string(a.Stderr) }

const defaultConcurrency = 4

// ghPRStateClient implements PRStateClient using the gh CLI via ghclient.
type ghPRStateClient struct {
	gh          ghAPIRunner
	concurrency int
}

// NewGHPRStateClient returns a PRStateClient backed by the given ghclient.Client.
// The client uses the existing daemon credential path (ghclient handles auth).
func NewGHPRStateClient(gh *ghclient.Client) PRStateClient {
	return &ghPRStateClient{gh: gh, concurrency: defaultConcurrency}
}

// prResponse is the JSON shape returned by `gh api … --jq '{state, merged}'`.
type prResponse struct {
	State  string `json:"state"`
	Merged bool   `json:"merged"`
}

// GetPRState calls `gh api repos/{owner}/{repo}/pulls/{number}` and maps
// the response to Open / Closed / Merged.
func (c *ghPRStateClient) GetPRState(ctx context.Context, owner, repo string, number int) (PRState, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/pulls/%d", owner, repo, number)
	out, err := c.gh.Output(ctx, "api", endpoint, "--jq", "{state: .state, merged: .merged}")
	if err != nil {
		return 0, classifyGHError(err)
	}
	return parseGHPRResponse(out)
}

// GetPRStates calls GetPRState for each unique PRRef, respecting concurrency limits.
func (c *ghPRStateClient) GetPRStates(ctx context.Context, refs []PRRef) (map[PRRef]PRState, error) {
	unique := dedup(refs)

	type result struct {
		ref   PRRef
		state PRState
		err   error
	}

	results := make(chan result, len(unique))
	sem := make(chan struct{}, c.concurrency)

	var wg sync.WaitGroup
	for _, ref := range unique {
		select {
		case <-ctx.Done():
			break
		default:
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

			state, err := c.GetPRState(ctx, ref.Owner, ref.Repo, ref.Number)
			results <- result{ref: ref, state: state, err: err}
		}()
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	states := make(map[PRRef]PRState, len(unique))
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

// dedup returns a slice with duplicate PRRefs removed (order not guaranteed).
func dedup(refs []PRRef) []PRRef {
	seen := make(map[PRRef]struct{}, len(refs))
	out := make([]PRRef, 0, len(refs))
	for _, r := range refs {
		if _, ok := seen[r]; !ok {
			seen[r] = struct{}{}
			out = append(out, r)
		}
	}
	return out
}

// parseGHPRResponse decodes the jq output and maps it to PRState.
func parseGHPRResponse(out []byte) (PRState, error) {
	var resp prResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return 0, fmt.Errorf("parsing gh api response: %w", err)
	}
	switch strings.ToLower(resp.State) {
	case "open":
		return Open, nil
	case "closed":
		if resp.Merged {
			return Merged, nil
		}
		return Closed, nil
	default:
		// Unknown state — safe fallback to Closed.
		return Closed, nil
	}
}

// classifyGHError converts a gh CLI error into a typed error.
// It first checks for *exec.ExitError (real binary), then for ghCLIError
// (test fakes).
func classifyGHError(err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return classifyByCLIError(execExitErrAdapter{exitErr})
	}
	var cliErr ghCLIError
	if errors.As(err, &cliErr) {
		return classifyByCLIError(cliErr)
	}
	return err
}

func classifyByCLIError(e ghCLIError) error {
	code := e.ExitCode()
	stderr := e.StderrMsg()
	lower := strings.ToLower(stderr)

	// 404 — not found
	if code == 404 || strings.Contains(stderr, "404") || strings.Contains(lower, "not found") {
		return ErrPRNotFound
	}

	// 403 with rate-limit indicators
	if (code == 403 || strings.Contains(stderr, "403")) &&
		(strings.Contains(lower, "rate limit") ||
			strings.Contains(lower, "api rate limit") ||
			strings.Contains(stderr, "X-RateLimit")) {
		return &ErrRateLimited{}
	}

	return &APIError{StatusCode: code, Message: strings.TrimSpace(stderr)}
}
