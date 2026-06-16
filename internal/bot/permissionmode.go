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

// PermissionModeResolver returns the claude permission mode string for the
// given thread. "" means bypassPermissions (default); "auto" means
// --permission-mode auto. The dispatcher uses the result to select the right
// claude CLI flags for the run.
//
// Tests inject a fake; nil disables label-based detection (bypassPermissions
// used unconditionally).
type PermissionModeResolver interface {
	Resolve(ctx context.Context, thread ThreadKey) string
}

const (
	// PermissionModeAuto selects --permission-mode auto.
	PermissionModeAuto = "auto"

	// permissionModeLabelTTL matches parentIssueLabelTTL: long enough to
	// amortise API cost across a flurry of mentions on the same issue,
	// short enough that an operator adding or removing the label is
	// honoured within a reasonable window.
	permissionModeLabelTTL = 10 * time.Minute
)

// labelPermissionModeResolver classifies a thread's permission mode by
// checking whether it carries the configured label. Results are memoised per
// ThreadKey with a TTL.
type labelPermissionModeResolver struct {
	label   string
	hc      *http.Client
	baseURL string
	ttl     time.Duration
	now     func() time.Time

	mu    sync.Mutex
	cache map[ThreadKey]permissionModeCacheEntry
}

type permissionModeCacheEntry struct {
	mode      string
	expiresAt time.Time
}

// NewPermissionModeLabelResolver builds a PermissionModeResolver that returns
// PermissionModeAuto when the thread carries the given label, and "" otherwise.
// label is the GitHub label name (e.g. "claude:auto-mode"); hc is an
// authenticated *http.Client.
//
// Returns nil when label is empty or hc is nil so the caller can pass it
// straight into DispatcherDeps without a second nil-check.
func NewPermissionModeLabelResolver(label string, hc *http.Client) PermissionModeResolver {
	if label == "" || hc == nil {
		return nil
	}
	return &labelPermissionModeResolver{
		label:   label,
		hc:      hc,
		baseURL: "https://api.github.com",
		ttl:     permissionModeLabelTTL,
		now:     time.Now,
		cache:   make(map[ThreadKey]permissionModeCacheEntry),
	}
}

// withBaseURL is a test seam: production code uses the default GitHub API
// base URL.
func (r *labelPermissionModeResolver) withBaseURL(u string) *labelPermissionModeResolver {
	r.baseURL = u
	return r
}

// Resolve returns PermissionModeAuto when the thread carries the configured
// label. A fetch error is logged and treated as "" (fail-safe: bypassPermissions
// is the safe default). Cache is checked first; a TTL miss triggers a fresh
// API call.
func (r *labelPermissionModeResolver) Resolve(ctx context.Context, thread ThreadKey) string {
	if thread.NameWithOwner == "" || thread.Number == 0 {
		return ""
	}

	r.mu.Lock()
	if entry, ok := r.cache[thread]; ok && entry.expiresAt.After(r.now()) {
		r.mu.Unlock()
		return entry.mode
	}
	r.mu.Unlock()

	mode, err := r.fetchMode(ctx, thread)
	if err != nil {
		slog.WarnContext(ctx, "bot: permission-mode label check failed",
			"event", "bot.permission_mode.check_failed",
			"thread", thread.String(),
			"label", r.label,
			"error", err)
		return ""
	}

	r.mu.Lock()
	r.cache[thread] = permissionModeCacheEntry{mode: mode, expiresAt: r.now().Add(r.ttl)}
	r.mu.Unlock()
	return mode
}

// fetchMode checks the label endpoint and returns PermissionModeAuto when the
// configured label is present, "" otherwise.
func (r *labelPermissionModeResolver) fetchMode(ctx context.Context, thread ThreadKey) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/issues/%d/labels", r.baseURL, thread.NameWithOwner, thread.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("build labels request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := r.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("labels fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return "", fmt.Errorf("labels fetch status=%d body=%s", resp.StatusCode, string(body))
	}

	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&labels); err != nil {
		return "", fmt.Errorf("decode labels: %w", err)
	}
	for _, l := range labels {
		if l.Name == r.label {
			return PermissionModeAuto, nil
		}
	}
	return "", nil
}
