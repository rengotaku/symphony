// Package sandboxauth provides pre-flight verification for the sandbox GH_TOKEN.
// It checks that a configured PAT has push access to the target repository
// before a long-running claude run is started, so scope-insufficient PATs
// are caught upfront rather than after hours of work (issue #278).
package sandboxauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Sentinel errors for hard pre-flight failures. Callers use errors.Is to
// distinguish them from transient / fail-open cases.
var (
	// ErrNoPushScope is returned when the PAT is valid but lacks push access.
	ErrNoPushScope = errors.New("PAT lacks contents:write (push) scope")
	// ErrInvalidPAT is returned when GitHub rejects the PAT (HTTP 401).
	ErrInvalidPAT = errors.New("PAT is invalid or expired")
	// ErrRepoNotVisible is returned when the PAT cannot read the repository (HTTP 404).
	ErrRepoNotVisible = errors.New("PAT cannot access repository (404): check repo visibility and PAT metadata:read permission")
)

// apiBase is the GitHub API base URL. Overridden in tests via package-level assignment.
var apiBase = "https://api.github.com"

// httpClient is the client used for GitHub API requests.
// Overridden in tests via package-level assignment.
var httpClient = &http.Client{Timeout: 10 * time.Second}

// VerifyPushScope checks that pat has push access to owner/repo.
//
// Returns nil when:
//   - pat is empty (no-op: sandbox falls back to installation token path)
//   - push access is confirmed (permissions.push == true)
//   - GitHub API is temporarily unavailable (5xx or network error): fail-open
//     so transient outages do not block runs; a warning is logged instead
//
// Returns a hard error when:
//   - ErrNoPushScope: PAT can read the repo but push is denied
//   - ErrInvalidPAT: PAT is rejected (HTTP 401)
//   - ErrRepoNotVisible: PAT cannot see the repo (HTTP 404)
func VerifyPushScope(ctx context.Context, pat, owner, repo string) error {
	if pat == "" {
		return nil
	}

	url := fmt.Sprintf("%s/repos/%s/%s", apiBase, owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("sandbox PAT preflight: build request: %w", err)
	}
	req.Header.Set("Authorization", "bearer "+pat)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := httpClient.Do(req)
	if err != nil {
		// Network error: fail-open — transient connectivity issues must not
		// silently kill runs that would otherwise succeed.
		slog.WarnContext(ctx, "sandbox PAT preflight: network error (fail-open)",
			"owner", owner, "repo", repo, "error", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusUnauthorized: // 401: PAT rejected
		return ErrInvalidPAT
	case http.StatusNotFound: // 404: repo not visible to PAT
		return ErrRepoNotVisible
	case http.StatusForbidden: // 403: access denied
		return ErrNoPushScope
	}

	if resp.StatusCode >= 500 {
		// GitHub API transient error: fail-open
		slog.WarnContext(ctx, "sandbox PAT preflight: GitHub API 5xx (fail-open)",
			"owner", owner, "repo", repo, "status", resp.StatusCode)
		return nil
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sandbox PAT preflight: unexpected status %d", resp.StatusCode)
	}

	var body struct {
		Permissions struct {
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		// Parse error: fail-open — e.g. GHES with different response shape
		slog.WarnContext(ctx, "sandbox PAT preflight: parse error (fail-open)",
			"owner", owner, "repo", repo, "error", err)
		return nil
	}

	if !body.Permissions.Push {
		return ErrNoPushScope
	}
	return nil
}
