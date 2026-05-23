package runner

// Pre-run OAuth token refresh.
//
// Sandbox mounts ~/.claude/.credentials.json read-only (DL13 ensures only the
// credentials file is exposed, not the full ~/.claude/). When the cached access
// token has expired, Claude Code inside the sandbox cannot persist a refreshed
// token back to disk, so it gives up with HTTP 401 and the run dies before any
// tool_use. ensureFreshOAuthToken refreshes the token on the host before the
// sandbox starts, guaranteeing that the access token mounted into the sandbox
// will outlive the run's max duration.
//
// Endpoint and client_id were observed in the claude-code v2.1.x binary
// (`strings ~/.local/share/claude/versions/2.1.133`):
//
//	TOKEN_URL = "https://platform.claude.com/v1/oauth/token"
//	CLIENT_ID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
//
// The refresh follows OAuth 2.0 RFC 6749 §6 (refresh_token grant) with a
// form-urlencoded body. The response is the standard token response (RFC 6749
// §5.1) and may rotate the refresh_token; any rotated value is persisted.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	defaultOAuthEndpoint = "https://platform.claude.com/v1/oauth/token"
	defaultOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

	// refreshHTTPTimeout caps the refresh round-trip. The endpoint usually
	// responds in well under a second; anything longer indicates trouble we
	// shouldn't block the run on.
	refreshHTTPTimeout = 10 * time.Second
)

// oauthCredentials mirrors the on-disk ~/.claude/.credentials.json structure.
// Only the claudeAiOauth subtree is used; other top-level keys (if any) are
// preserved by re-encoding through this struct since none have been observed
// to date.
type oauthCredentials struct {
	ClaudeAiOauth oauthClaudeAiOauth `json:"claudeAiOauth"`
}

type oauthClaudeAiOauth struct {
	AccessToken      string   `json:"accessToken"`
	RefreshToken     string   `json:"refreshToken"`
	ExpiresAt        int64    `json:"expiresAt"` // unix milliseconds
	Scopes           []string `json:"scopes,omitempty"`
	SubscriptionType string   `json:"subscriptionType,omitempty"`
	RateLimitTier    string   `json:"rateLimitTier,omitempty"`
}

// oauthRefresher performs the refresh_token grant against the Claude Code
// OAuth endpoint.
type oauthRefresher struct {
	endpoint string
	clientID string
	client   *http.Client
}

// newOAuthRefresher constructs a refresher pointing at the given endpoint.
// The httpClient is used as-is; pass an http.Client with an appropriate timeout.
func newOAuthRefresher(endpoint, clientID string, httpClient *http.Client) *oauthRefresher {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: refreshHTTPTimeout}
	}
	return &oauthRefresher{endpoint: endpoint, clientID: clientID, client: httpClient}
}

// defaultOAuthRefresher returns a refresher targeting Claude Code's production
// OAuth endpoint. httpClient may be nil; in that case a default client with
// refreshHTTPTimeout is used.
func defaultOAuthRefresher(httpClient *http.Client) *oauthRefresher {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: refreshHTTPTimeout}
	}
	return newOAuthRefresher(defaultOAuthEndpoint, defaultOAuthClientID, httpClient)
}

// shouldRefresh reports whether a token expiring at expiresAtMs (unix ms) is
// stale enough to refresh given the safety margin. A zero expiresAt is treated
// as stale because it implies the token state is unknown.
func shouldRefresh(expiresAtMs int64, now time.Time, margin time.Duration) bool {
	if expiresAtMs <= 0 {
		return true
	}
	deadline := time.UnixMilli(expiresAtMs)
	return !deadline.After(now.Add(margin))
}

// readCredentials reads and decodes the credentials file. A shared advisory
// lock is held for the duration of the read so a concurrent symphony refresh
// cannot tear the file mid-read.
func readCredentials(path string) (*oauthCredentials, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open credentials: %w", err)
	}
	defer func() { _ = f.Close() }()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return nil, fmt.Errorf("lock credentials (shared): %w", err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read credentials: %w", err)
	}

	var creds oauthCredentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("parse credentials: %w", err)
	}
	if creds.ClaudeAiOauth.RefreshToken == "" {
		return nil, errors.New("credentials missing refresh_token; recovery requires re-login")
	}
	return &creds, nil
}

// writeCredentialsAtomic writes creds to path using the temp-file + rename
// idiom under an exclusive advisory lock. Permissions are 0600.
//
// The lock is taken on the destination file (creating it 0600 if absent) so
// concurrent refreshers serialize on the same fd. The actual write goes to a
// sibling temp file which is then atomically renamed over the destination,
// guaranteeing that any reader sees either the old or new file in full.
func writeCredentialsAtomic(path string, creds *oauthCredentials) error {
	dir := filepath.Dir(path)

	lockFile, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open lock target: %w", err)
	}
	defer func() { _ = lockFile.Close() }()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock credentials (exclusive): %w", err)
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	tmp, err := os.CreateTemp(dir, ".credentials.json.tmp.*")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp: %w", err)
	}

	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(creds); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("encode credentials: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp to credentials: %w", err)
	}
	cleanupTemp = false
	return nil
}

// oauthTokenResponse is the OAuth 2.0 §5.1 token response. We tolerate any
// extra fields the server might add by leaving struct fields un-strict.
type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int64  `json:"expires_in"` // seconds
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// refresh executes one refresh_token grant and returns an updated
// oauthClaudeAiOauth that preserves fields the response does not carry
// (subscriptionType, rateLimitTier).
func (r *oauthRefresher) refresh(ctx context.Context, current oauthClaudeAiOauth) (oauthClaudeAiOauth, error) {
	if current.RefreshToken == "" {
		return oauthClaudeAiOauth{}, errors.New("refresh: missing refresh_token")
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", current.RefreshToken)
	form.Set("client_id", r.clientID)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthClaudeAiOauth{}, fmt.Errorf("build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		return oauthClaudeAiOauth{}, fmt.Errorf("oauth refresh: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Body is bounded by the server; safe to surface a small slice for
		// diagnostics. Tokens are never echoed back, so no leak risk.
		const snippetMax = 200
		snippet := string(body)
		if len(snippet) > snippetMax {
			snippet = snippet[:snippetMax]
		}
		return oauthClaudeAiOauth{}, fmt.Errorf("oauth refresh: HTTP %d: %s", resp.StatusCode, snippet)
	}

	var tr oauthTokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return oauthClaudeAiOauth{}, fmt.Errorf("decode oauth response: %w", err)
	}
	if tr.AccessToken == "" {
		return oauthClaudeAiOauth{}, errors.New("oauth refresh: response missing access_token")
	}

	updated := current
	updated.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		updated.RefreshToken = tr.RefreshToken
	}
	if tr.ExpiresIn > 0 {
		updated.ExpiresAt = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second).UnixMilli()
	}
	if tr.Scope != "" {
		updated.Scopes = strings.Fields(tr.Scope)
	}
	return updated, nil
}

// EnsureOAuthForPool refreshes ~/.claude/.credentials.json on the host so the
// access token will remain valid for the entire lifetime of a pool process.
// maxAge is the pool's maximum process age (e.g. PoolMaxProcessAgeMin converted
// to time.Duration); the margin is maxAge + 5 min so a token that would expire
// during the pool's lifetime is refreshed at spawn time.
//
// If the credentials file does not exist (e.g. user not logged in), this is a
// no-op so the spawn still proceeds and claude will surface the auth error.
// Exported for use by internal/runner/pool (import cycle-safe: pool → runner).
func EnsureOAuthForPool(ctx context.Context, home string, maxAge time.Duration) error {
	path := filepath.Join(home, ".claude", ".credentials.json")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat credentials: %w", err)
	}
	return ensureFreshOAuthToken(ctx, path, defaultOAuthRefresher(nil), maxAge)
}

// ensureFreshOAuthToken reads credentials at path, refreshes them if the
// access token would not survive a run of runMaxDuration plus a small margin,
// and writes the updated credentials back atomically.
//
// Returns nil if the file is already fresh or was successfully refreshed.
// Returns a non-nil error if the file cannot be read or the refresh failed —
// callers should treat this as a pre-claude failure.
func ensureFreshOAuthToken(ctx context.Context, path string, refresher *oauthRefresher, runMaxDuration time.Duration) error {
	creds, err := readCredentials(path)
	if err != nil {
		return fmt.Errorf("ensure fresh oauth token: %w", err)
	}

	// 5 minutes of headroom on top of the run budget so we never refresh inside
	// the sandbox where credentials are read-only.
	margin := runMaxDuration + 5*time.Minute
	if !shouldRefresh(creds.ClaudeAiOauth.ExpiresAt, time.Now(), margin) {
		return nil
	}

	updated, err := refresher.refresh(ctx, creds.ClaudeAiOauth)
	if err != nil {
		return fmt.Errorf("ensure fresh oauth token: %w", err)
	}

	creds.ClaudeAiOauth = updated
	if err := writeCredentialsAtomic(path, creds); err != nil {
		return fmt.Errorf("ensure fresh oauth token: persist refreshed credentials: %w", err)
	}
	return nil
}
