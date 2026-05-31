package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// ParentIssueChecker reports whether the given thread is a parent issue
// (carries the configured label OR has at least one sub-issue linked via the
// GitHub sub-issues REST API). The dispatcher uses the result to apply
// discussion-only mode (tool-level block + prompt footer) so a parent issue
// cannot be turned directly into an implementation turn by an @s mention.
//
// The production implementation queries GitHub and caches results per
// ThreadKey with a TTL. Tests inject a fake; nil disables detection.
type ParentIssueChecker interface {
	IsParentIssue(ctx context.Context, thread ThreadKey) bool
}

// parentIssueLabelTTL matches commandBoardLabelTTL: long enough to amortise
// API cost across a flurry of mentions on the same issue, short enough that
// an operator adding or removing the label is honoured within a reasonable
// window.
const parentIssueLabelTTL = 10 * time.Minute

// labelParentIssueChecker classifies a thread as a parent issue when it
// carries the configured label OR when the GitHub sub-issues REST API reports
// at least one linked sub-issue. Results are memoised per ThreadKey with a
// TTL.
type labelParentIssueChecker struct {
	label   string
	hc      *http.Client
	baseURL string
	ttl     time.Duration
	now     func() time.Time

	mu    sync.Mutex
	cache map[ThreadKey]parentIssueCacheEntry
}

type parentIssueCacheEntry struct {
	isParentIssue bool
	expiresAt     time.Time
}

// NewParentIssueLabelChecker builds a ParentIssueChecker that classifies an
// issue as a parent issue when it carries label OR has at least one sub-issue.
// label is the GitHub label name (e.g. "parent-issue"); hc is an authenticated
// *http.Client — typically the same client that injects the GitHub App
// installation token.
//
// Returns nil when label is empty or hc is nil so the caller can pass it
// straight into DispatcherDeps without a second nil-check.
func NewParentIssueLabelChecker(label string, hc *http.Client) ParentIssueChecker {
	if label == "" || hc == nil {
		return nil
	}
	return &labelParentIssueChecker{
		label:   label,
		hc:      hc,
		baseURL: "https://api.github.com",
		ttl:     parentIssueLabelTTL,
		now:     time.Now,
		cache:   make(map[ThreadKey]parentIssueCacheEntry),
	}
}

// withBaseURL is a test seam: production code uses the default GitHub API
// base URL.
func (c *labelParentIssueChecker) withBaseURL(u string) *labelParentIssueChecker {
	c.baseURL = u
	return c
}

// IsParentIssue returns true when the thread carries the configured label or
// has at least one sub-issue. A REST fetch error is logged and treated as
// false — the same safe-degradation pattern as labelCommandBoardChecker:
// false negatives (miss a real parent issue once) are preferable to false
// positives (block normal implementation work permanently).
func (c *labelParentIssueChecker) IsParentIssue(ctx context.Context, thread ThreadKey) bool {
	if thread.NameWithOwner == "" || thread.Number == 0 {
		return false
	}

	c.mu.Lock()
	if entry, ok := c.cache[thread]; ok && entry.expiresAt.After(c.now()) {
		c.mu.Unlock()
		return entry.isParentIssue
	}
	c.mu.Unlock()

	hit, err := c.fetchIsParentIssue(ctx, thread)
	if err != nil {
		slog.WarnContext(ctx, "bot: parent-issue check failed",
			"event", "bot.parent_issue.check_failed",
			"thread", thread.String(),
			"label", c.label,
			"error", err)
		return false
	}

	c.mu.Lock()
	c.cache[thread] = parentIssueCacheEntry{isParentIssue: hit, expiresAt: c.now().Add(c.ttl)}
	c.mu.Unlock()
	return hit
}

// fetchIsParentIssue checks the label first (one API call) and only queries
// sub-issues when the label is absent (second API call). Short-circuits on
// label hit to avoid the sub-issues call for the common operator-labelled
// case.
func (c *labelParentIssueChecker) fetchIsParentIssue(ctx context.Context, thread ThreadKey) (bool, error) {
	hasLabel, err := c.fetchHasLabel(ctx, thread)
	if err != nil {
		return false, err
	}
	if hasLabel {
		return true, nil
	}
	return c.fetchHasSubIssues(ctx, thread)
}

// fetchHasLabel hits /repos/{owner}/{repo}/issues/{n}/labels and reports
// whether the configured label name is present.
func (c *labelParentIssueChecker) fetchHasLabel(ctx context.Context, thread ThreadKey) (bool, error) {
	url := fmt.Sprintf("%s/repos/%s/issues/%d/labels", c.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return false, fmt.Errorf("build labels request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("labels fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return false, fmt.Errorf("labels fetch status=%d body=%s", resp.StatusCode, string(body))
	}

	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&labels); err != nil {
		return false, fmt.Errorf("decode labels: %w", err)
	}
	for _, l := range labels {
		if l.Name == c.label {
			return true, nil
		}
	}
	return false, nil
}

// fetchHasSubIssues hits /repos/{owner}/{repo}/issues/{n}/sub_issues?per_page=1
// and reports whether at least one sub-issue is linked. A 404 response means
// the sub-issues feature is unavailable or no sub-issues exist — treated as
// false without an error.
func (c *labelParentIssueChecker) fetchHasSubIssues(ctx context.Context, thread ThreadKey) (bool, error) {
	url := fmt.Sprintf("%s/repos/%s/issues/%d/sub_issues?per_page=1", c.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return false, fmt.Errorf("build sub_issues request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("sub_issues fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return false, fmt.Errorf("sub_issues fetch status=%d body=%s", resp.StatusCode, string(body))
	}

	var subs []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&subs); err != nil {
		return false, fmt.Errorf("decode sub_issues: %w", err)
	}
	return len(subs) > 0, nil
}
