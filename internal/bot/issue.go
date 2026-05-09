package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// IssueContextFetcher loads the issue body and recent comments needed to
// build a Q&A prompt. It is separate from CommentClient (which is tuned
// for ETag-aware diff polling) because the prompt path wants a one-shot
// "give me the latest N comments" with no cursor semantics.
type IssueContextFetcher struct {
	hc      *http.Client
	baseURL string
}

// NewIssueContextFetcher wires a fetcher on top of an authenticated http
// client. baseURL defaults to https://api.github.com.
func NewIssueContextFetcher(hc *http.Client) *IssueContextFetcher {
	return &IssueContextFetcher{hc: hc, baseURL: "https://api.github.com"}
}

// withBaseURL is a test seam.
func (f *IssueContextFetcher) withBaseURL(u string) *IssueContextFetcher {
	f.baseURL = u
	return f
}

// FetchIssueBody returns the body field of an issue or PR. An empty string
// is returned without error when the issue has no body, since "no body" is
// a valid prompt input.
func (f *IssueContextFetcher) FetchIssueBody(ctx context.Context, thread ThreadKey) (string, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d", f.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("build issue request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := f.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch issue: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return "", fmt.Errorf("fetch issue %s: HTTP %d body=%s", thread.String(), resp.StatusCode, string(body))
	}
	var v struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", fmt.Errorf("decode issue: %w", err)
	}
	return v.Body, nil
}

// FetchRecentComments returns the latest `count` comments on the thread
// ordered oldest → newest (GitHub returns oldest-first by default; we keep
// that order so the prompt template can render them chronologically).
//
// The response is fetched without a `since` filter so it covers the whole
// thread; `count` is enforced client-side after sorting in case the API
// returns more than the requested page size.
func (f *IssueContextFetcher) FetchRecentComments(ctx context.Context, thread ThreadKey, count int) ([]Comment, error) {
	if count <= 0 {
		return nil, nil
	}
	endpoint := fmt.Sprintf("%s/repos/%s/issues/%d/comments?per_page=100", f.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build comments request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := f.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch comments: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("fetch comments %s: HTTP %d body=%s", thread.String(), resp.StatusCode, string(body))
	}
	var all []Comment
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil {
		return nil, fmt.Errorf("decode comments: %w", err)
	}
	if len(all) > count {
		all = all[len(all)-count:]
	}
	return all, nil
}
