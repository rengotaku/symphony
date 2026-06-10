package contextdoc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RateLimitError is returned when the GitHub API responds with a rate-limit
// status: 403 with X-RateLimit-Remaining: 0, or 429 (secondary rate limit).
// Callers can use errors.As to detect this and stop making further API calls.
type RateLimitError struct {
	StatusCode int
	RetryAfter time.Duration // 0 when Retry-After header is absent
}

func (e *RateLimitError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("GitHub API rate limit (status %d, retry after %s)", e.StatusCode, e.RetryAfter)
	}
	return fmt.Sprintf("GitHub API rate limit (status %d)", e.StatusCode)
}

// Issue is the minimal slice of GitHub Issue fields we need to render a
// context document. Body is left empty (not fetched) for siblings the caller
// never plans to write — see FetchTree's `withBodies` argument.
type Issue struct {
	Owner          string
	Repo           string
	Number         int
	Title          string
	Body           string
	State          string // "open" / "closed"
	ParentIssueURL string // empty when this is a top-level issue
}

// Tree is the result of walking up to the top-level parent and back down
// through all sub-issues (depth-first). Children flat-includes every
// descendant — grandchildren are not nested separately.
type Tree struct {
	TopLevel Issue
	Children []Issue
}

// HTTPDoer is the small slice of *http.Client used by FetchTree. Tests inject
// a custom Doer (e.g. one that redirects api.github.com → httptest.Server).
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// FetchTree resolves the top-level parent of startNumber and returns the
// flat list of every descendant of that top-level parent. The descendant
// list excludes the top-level itself.
//
// The walk strategy:
//  1. Fetch startNumber's issue payload.
//  2. While ParentIssueURL is non-empty, fetch the parent and recurse.
//     The top-level is the first issue with an empty ParentIssueURL.
//  3. From the top-level, walk /sub_issues recursively, collecting every
//     descendant into a flat slice.
//
// The walk has a depth cap of 16 to short-circuit pathological self-referential
// chains rather than infinite-loop. In practice issue trees are 2–3 levels deep.
func FetchTree(ctx context.Context, doer HTTPDoer, owner, repo string, startNumber int) (*Tree, error) {
	start, err := fetchIssue(ctx, doer, owner, repo, startNumber)
	if err != nil {
		return nil, fmt.Errorf("contextdoc: fetch start #%d: %w", startNumber, err)
	}

	top, err := resolveTopLevel(ctx, doer, *start)
	if err != nil {
		return nil, fmt.Errorf("contextdoc: resolve top-level: %w", err)
	}

	descendants, err := collectDescendants(ctx, doer, top.Owner, top.Repo, top.Number)
	if err != nil {
		return nil, fmt.Errorf("contextdoc: collect descendants: %w", err)
	}

	return &Tree{TopLevel: *top, Children: descendants}, nil
}

const maxParentDepth = 16

// resolveTopLevel walks up parent_issue_url until it finds an issue with no
// parent. Returns an error when the chain exceeds maxParentDepth.
func resolveTopLevel(ctx context.Context, doer HTTPDoer, start Issue) (*Issue, error) {
	current := start
	for depth := 0; depth < maxParentDepth; depth++ {
		if current.ParentIssueURL == "" {
			return &current, nil
		}
		parentNum, parentOwner, parentRepo, err := ParseGitHubIssueURL(current.ParentIssueURL)
		if err != nil {
			return nil, fmt.Errorf("parent URL: %w", err)
		}
		parent, fetchErr := fetchIssue(ctx, doer, parentOwner, parentRepo, parentNum)
		if fetchErr != nil {
			return nil, fmt.Errorf("fetch parent #%d: %w", parentNum, fetchErr)
		}
		current = *parent
	}
	return nil, fmt.Errorf("parent chain exceeded depth %d (cycle?)", maxParentDepth)
}

// collectDescendants flattens every sub-issue descendant of (owner, repo, parent).
// Both open and closed sub-issues are included — the context document needs all
// of them so Claude can see open work in progress alongside finished work.
func collectDescendants(ctx context.Context, doer HTTPDoer, owner, repo string, parent int) ([]Issue, error) {
	var out []Issue
	seen := map[int]struct{}{parent: {}} // guard against accidental self-reference

	var walk func(number int, depth int) error
	walk = func(number int, depth int) error {
		if depth > maxParentDepth {
			return fmt.Errorf("descendant tree exceeded depth %d (cycle?)", maxParentDepth)
		}
		subs, err := fetchSubIssues(ctx, doer, owner, repo, number)
		if err != nil {
			return err
		}
		for _, s := range subs {
			if _, dup := seen[s.Number]; dup {
				continue
			}
			seen[s.Number] = struct{}{}
			out = append(out, s)
			if err := walk(s.Number, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(parent, 0); err != nil {
		return nil, err
	}
	return out, nil
}

// fetchIssue returns one issue's title/body/state/parent_issue_url.
func fetchIssue(ctx context.Context, doer HTTPDoer, owner, repo string, number int) (*Issue, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d", owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if rl := rateLimitError(resp); rl != nil {
		return nil, rl
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d for %s/%s#%d: %s",
			resp.StatusCode, owner, repo, number, body)
	}

	var p struct {
		Number         int    `json:"number"`
		Title          string `json:"title"`
		Body           string `json:"body"`
		State          string `json:"state"`
		ParentIssueURL string `json:"parent_issue_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &Issue{
		Owner:          owner,
		Repo:           repo,
		Number:         p.Number,
		Title:          p.Title,
		Body:           p.Body,
		State:          p.State,
		ParentIssueURL: p.ParentIssueURL,
	}, nil
}

// fetchSubIssues lists direct sub-issues (both open and closed) of (owner,
// repo, parent). A 404 response is treated as "no sub-issues" rather than an
// error, since the GitHub sub-issues feature returns 404 for issues that do
// not use it.
func fetchSubIssues(ctx context.Context, doer HTTPDoer, owner, repo string, parent int) ([]Issue, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/sub_issues?per_page=100",
		owner, repo, parent)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build sub_issues request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do sub_issues request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if rl := rateLimitError(resp); rl != nil {
		return nil, rl
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API sub_issues %d for %s/%s#%d: %s",
			resp.StatusCode, owner, repo, parent, body)
	}

	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode sub_issues: %w", err)
	}

	out := make([]Issue, 0, len(raw))
	for _, r := range raw {
		out = append(out, Issue{
			Owner:  owner,
			Repo:   repo,
			Number: r.Number,
			Title:  r.Title,
			Body:   r.Body,
			State:  r.State,
		})
	}
	return out, nil
}

// rateLimitError returns a *RateLimitError when resp indicates a GitHub API
// rate limit (status 429, or 403 with X-RateLimit-Remaining: 0). Returns nil
// for all other responses. The caller is responsible for draining resp.Body.
func rateLimitError(resp *http.Response) *RateLimitError {
	isRateLimit := resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0")
	if !isRateLimit {
		return nil
	}
	ra := parseRetryAfter(resp.Header.Get("Retry-After"))
	_, _ = io.Copy(io.Discard, resp.Body) // drain so the connection can be reused
	return &RateLimitError{StatusCode: resp.StatusCode, RetryAfter: ra}
}

// parseRetryAfter converts a Retry-After header value (integer seconds) to a
// time.Duration. Returns 0 when the header is absent or non-numeric.
func parseRetryAfter(s string) time.Duration {
	if s == "" {
		return 0
	}
	secs, err := strconv.Atoi(s)
	if err != nil || secs <= 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// ParseGitHubIssueURL extracts (number, owner, repo) from a GitHub issue URL.
// Exported so callers that already have a URL string can reuse the same parser.
//
// Both URL forms GitHub uses are accepted, since both reduce to
// "owner/repo/issues/N" once their prefix is stripped:
//   - HTML form:     "https://github.com/owner/repo/issues/42"
//   - REST API form: "https://api.github.com/repos/owner/repo/issues/42"
//
// The API form matters because fields like an issue's parent_issue_url are
// returned by the REST API in that form — parsing only the HTML form made
// resolveTopLevel fail for every sub-issue that has a parent (#728).
func ParseGitHubIssueURL(u string) (number int, owner, repo string, err error) {
	s := u
	switch {
	case strings.HasPrefix(s, "https://api.github.com/repos/"):
		s = strings.TrimPrefix(s, "https://api.github.com/repos/")
	case strings.HasPrefix(s, "http://api.github.com/repos/"):
		s = strings.TrimPrefix(s, "http://api.github.com/repos/")
	case strings.HasPrefix(s, "https://github.com/"):
		s = strings.TrimPrefix(s, "https://github.com/")
	case strings.HasPrefix(s, "http://github.com/"):
		s = strings.TrimPrefix(s, "http://github.com/")
	}
	parts := strings.Split(s, "/")
	if len(parts) < 4 || parts[2] != "issues" {
		return 0, "", "", fmt.Errorf("invalid GitHub issue URL: %q", u)
	}
	n, parseErr := strconv.Atoi(parts[3])
	if parseErr != nil {
		return 0, "", "", fmt.Errorf("issue number in URL %q: %w", u, parseErr)
	}
	return n, parts[0], parts[1], nil
}
