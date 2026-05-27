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

// CommandBoardChecker reports whether the given thread is a command-board
// issue/PR. The dispatcher uses the result to (a) append the no-direct-PR
// footer to the prompt and (b) route the fallback path into discussion-only
// mode (DisableEditing=true).
//
// The production implementation queries GitHub for the issue's labels and
// caches the result per ThreadKey with a TTL. Tests inject a fake; nil
// disables label-based detection so the dispatcher falls back to the
// static env-numbers list alone.
type CommandBoardChecker interface {
	IsCommandBoard(ctx context.Context, thread ThreadKey) bool
}

// commandBoardLabelTTL bounds how long a single thread's command-board
// classification stays cached. Long enough that a flurry of mentions on
// the same issue costs one API call, short enough that an operator who
// removes the label is honoured within a reasonable window.
const commandBoardLabelTTL = 10 * time.Minute

// labelCommandBoardChecker fetches a thread's GitHub labels and reports
// whether the configured command-board label is present. Results are
// memoised per ThreadKey with a TTL.
type labelCommandBoardChecker struct {
	label   string
	hc      *http.Client
	baseURL string
	ttl     time.Duration
	now     func() time.Time

	mu    sync.Mutex
	cache map[ThreadKey]labelCacheEntry
}

type labelCacheEntry struct {
	isCommandBoard bool
	expiresAt      time.Time
}

// NewCommandBoardLabelChecker builds a CommandBoardChecker that queries
// GitHub for the labels on the issue/PR. label is the label name to look
// for (e.g. "claude-command-board"); hc is an authenticated *http.Client
// — typically the same client produced by bot.NewClient that injects the
// GitHub App installation token.
//
// Returns nil when label is empty or hc is nil so the caller can pass it
// straight into DispatcherDeps without a second nil-check.
func NewCommandBoardLabelChecker(label string, hc *http.Client) CommandBoardChecker {
	if label == "" || hc == nil {
		return nil
	}
	return &labelCommandBoardChecker{
		label:   label,
		hc:      hc,
		baseURL: "https://api.github.com",
		ttl:     commandBoardLabelTTL,
		now:     time.Now,
		cache:   make(map[ThreadKey]labelCacheEntry),
	}
}

// withBaseURL is a test seam: production code uses the default GitHub API
// base URL.
func (c *labelCommandBoardChecker) withBaseURL(u string) *labelCommandBoardChecker {
	c.baseURL = u
	return c
}

// IsCommandBoard returns true when the configured label is present on the
// thread's issue/PR. A REST fetch error is logged and treated as "not a
// command-board issue" — the safer default for false negatives is to leave
// the prompt untouched rather than mis-blocking normal work; we accept the
// regression risk because the env-numbers list (checked by the dispatcher
// before this checker fires) covers the long-running command-board issues
// that operators already know about.
func (c *labelCommandBoardChecker) IsCommandBoard(ctx context.Context, thread ThreadKey) bool {
	if thread.NameWithOwner == "" || thread.Number == 0 {
		return false
	}

	c.mu.Lock()
	if entry, ok := c.cache[thread]; ok && entry.expiresAt.After(c.now()) {
		c.mu.Unlock()
		return entry.isCommandBoard
	}
	c.mu.Unlock()

	hit, err := c.fetchHasLabel(ctx, thread)
	if err != nil {
		slog.WarnContext(ctx, "bot: command-board label fetch failed",
			"event", "bot.command_board.label_fetch_failed",
			"thread", thread.String(),
			"label", c.label,
			"error", err)
		return false
	}

	c.mu.Lock()
	c.cache[thread] = labelCacheEntry{isCommandBoard: hit, expiresAt: c.now().Add(c.ttl)}
	c.mu.Unlock()
	return hit
}

// fetchHasLabel hits /repos/{owner}/{repo}/issues/{n}/labels and reports
// whether the configured label name is in the response. The endpoint is
// shared between issues and PRs (the PR number plugs into the same path).
func (c *labelCommandBoardChecker) fetchHasLabel(ctx context.Context, thread ThreadKey) (bool, error) {
	url := fmt.Sprintf("%s/repos/%s/issues/%d/labels", c.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return false, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("labels fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		// Treat 404 (issue moved/deleted/permission gap) as "no label".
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
