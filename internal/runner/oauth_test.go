package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validCredentialsJSON = `{
  "claudeAiOauth": {
    "accessToken": "old-access-token",
    "refreshToken": "old-refresh-token",
    "expiresAt": 1000,
    "scopes": ["user:inference", "user:profile"],
    "subscriptionType": "max",
    "rateLimitTier": "tier-1"
  }
}`

func writeTempCredentials(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestShouldRefresh(t *testing.T) {
	now := time.UnixMilli(10_000_000)
	margin := 35 * time.Minute

	cases := []struct {
		name      string
		expiresMs int64
		want      bool
	}{
		{"already expired", now.Add(-1 * time.Minute).UnixMilli(), true},
		{"within margin", now.Add(10 * time.Minute).UnixMilli(), true},
		{"exactly at margin", now.Add(margin).UnixMilli(), true},
		{"safely fresh", now.Add(2 * time.Hour).UnixMilli(), false},
		{"missing/zero expiresAt", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, shouldRefresh(tc.expiresMs, now, margin))
		})
	}
}

func TestReadCredentials_OK(t *testing.T) {
	path := writeTempCredentials(t, validCredentialsJSON)

	creds, err := readCredentials(path)
	require.NoError(t, err)

	assert.Equal(t, "old-access-token", creds.ClaudeAiOauth.AccessToken)
	assert.Equal(t, "old-refresh-token", creds.ClaudeAiOauth.RefreshToken)
	assert.Equal(t, int64(1000), creds.ClaudeAiOauth.ExpiresAt)
	assert.Equal(t, "max", creds.ClaudeAiOauth.SubscriptionType)
	assert.Equal(t, "tier-1", creds.ClaudeAiOauth.RateLimitTier)
	assert.Equal(t, []string{"user:inference", "user:profile"}, creds.ClaudeAiOauth.Scopes)
}

func TestReadCredentials_Missing(t *testing.T) {
	_, err := readCredentials(filepath.Join(t.TempDir(), "nope.json"))
	assert.Error(t, err)
}

func TestReadCredentials_Malformed(t *testing.T) {
	path := writeTempCredentials(t, `{ not valid json `)
	_, err := readCredentials(path)
	assert.Error(t, err)
}

func TestReadCredentials_MissingRefreshToken(t *testing.T) {
	path := writeTempCredentials(t, `{"claudeAiOauth":{"accessToken":"a","expiresAt":1}}`)
	_, err := readCredentials(path)
	assert.Error(t, err, "refresh_token absence must be reported (no recovery possible)")
}

func TestWriteCredentialsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".credentials.json")

	creds := &oauthCredentials{
		ClaudeAiOauth: oauthClaudeAiOauth{
			AccessToken:  "new-access",
			RefreshToken: "new-refresh",
			ExpiresAt:    99999,
			Scopes:       []string{"a", "b"},
		},
	}
	require.NoError(t, writeCredentialsAtomic(path, creds))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "credentials file must be 0600")

	roundTrip, err := readCredentials(path)
	require.NoError(t, err)
	assert.Equal(t, "new-access", roundTrip.ClaudeAiOauth.AccessToken)
	assert.Equal(t, "new-refresh", roundTrip.ClaudeAiOauth.RefreshToken)
	assert.Equal(t, int64(99999), roundTrip.ClaudeAiOauth.ExpiresAt)

	// Verify no temp file is left behind in the directory.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.Equal(t, ".credentials.json", e.Name(),
			"writeCredentialsAtomic should clean up its temp file via rename")
	}
}

// fakeOAuthServer captures the last request and returns the configured response.
type fakeOAuthServer struct {
	*httptest.Server
	lastBody        []byte
	lastContentType string
	lastMethod      string
	lastPath        string
	respStatus      int
	respBody        string
}

func newFakeOAuthServer(respStatus int, respBody string) *fakeOAuthServer {
	f := &fakeOAuthServer{respStatus: respStatus, respBody: respBody}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lastMethod = r.Method
		f.lastPath = r.URL.Path
		f.lastContentType = r.Header.Get("Content-Type")
		f.lastBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.respStatus)
		_, _ = io.WriteString(w, f.respBody)
	}))
	return f
}

func TestRefresher_Success(t *testing.T) {
	resp := `{
		"access_token": "fresh-access",
		"refresh_token": "rotated-refresh",
		"expires_in": 28800,
		"token_type": "Bearer",
		"scope": "user:inference user:profile"
	}`
	srv := newFakeOAuthServer(http.StatusOK, resp)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "fake-client-id", srv.Client())

	current := oauthClaudeAiOauth{
		AccessToken:      "old-access",
		RefreshToken:     "old-refresh",
		ExpiresAt:        1,
		SubscriptionType: "max",
		RateLimitTier:    "tier-1",
	}
	before := time.Now()
	updated, err := r.refresh(context.Background(), current)
	after := time.Now()
	require.NoError(t, err)

	// Request side
	assert.Equal(t, http.MethodPost, srv.lastMethod)
	assert.Equal(t, "application/x-www-form-urlencoded", srv.lastContentType,
		"OAuth 2.0 spec (RFC 6749 §4.1.3) requires form-urlencoded body")

	form, err := url.ParseQuery(string(srv.lastBody))
	require.NoError(t, err)
	assert.Equal(t, "refresh_token", form.Get("grant_type"))
	assert.Equal(t, "old-refresh", form.Get("refresh_token"))
	assert.Equal(t, "fake-client-id", form.Get("client_id"))

	// Response parsing
	assert.Equal(t, "fresh-access", updated.AccessToken)
	assert.Equal(t, "rotated-refresh", updated.RefreshToken,
		"rotated refresh_token from server must be persisted")
	assert.Equal(t, []string{"user:inference", "user:profile"}, updated.Scopes,
		"scope is space-separated and must be split into Scopes slice")

	// expiresAt should be approximately now + 28800s (in ms)
	expectedMin := before.Add(28800 * time.Second).UnixMilli()
	expectedMax := after.Add(28800 * time.Second).UnixMilli()
	assert.GreaterOrEqual(t, updated.ExpiresAt, expectedMin)
	assert.LessOrEqual(t, updated.ExpiresAt, expectedMax)

	// Fields not in response must be preserved
	assert.Equal(t, "max", updated.SubscriptionType)
	assert.Equal(t, "tier-1", updated.RateLimitTier)
}

func TestRefresher_NoRefreshTokenRotation(t *testing.T) {
	// Some servers don't rotate refresh_token; the original must be preserved.
	resp := `{"access_token":"a","expires_in":3600,"token_type":"Bearer"}`
	srv := newFakeOAuthServer(http.StatusOK, resp)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	updated, err := r.refresh(context.Background(), oauthClaudeAiOauth{RefreshToken: "keep-me"})
	require.NoError(t, err)
	assert.Equal(t, "keep-me", updated.RefreshToken)
}

func TestRefresher_Error(t *testing.T) {
	srv := newFakeOAuthServer(http.StatusUnauthorized, `{"error":"invalid_grant"}`)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	_, err := r.refresh(context.Background(), oauthClaudeAiOauth{RefreshToken: "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestRefresher_ContextCanceled(t *testing.T) {
	srv := newFakeOAuthServer(http.StatusOK, `{}`)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.refresh(ctx, oauthClaudeAiOauth{RefreshToken: "x"})
	require.Error(t, err)
}

func TestEnsureFreshOAuthToken_NoRefreshNeeded(t *testing.T) {
	// Credentials with expiresAt far in the future.
	future := time.Now().Add(8 * time.Hour).UnixMilli()
	content := `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r","expiresAt":` +
		jsonNumber(future) + `}}`
	path := writeTempCredentials(t, content)

	// Server should never be called.
	srv := newFakeOAuthServer(http.StatusInternalServerError, `{"error":"should not be called"}`)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	require.NoError(t, ensureFreshOAuthToken(context.Background(), path, r, 30*time.Minute))

	assert.Empty(t, srv.lastBody, "no refresh request should have been made")

	// File must be unchanged.
	creds, err := readCredentials(path)
	require.NoError(t, err)
	assert.Equal(t, "a", creds.ClaudeAiOauth.AccessToken)
}

func TestEnsureFreshOAuthToken_RefreshSuccess(t *testing.T) {
	// Expired credentials.
	past := time.Now().Add(-1 * time.Hour).UnixMilli()
	content := `{"claudeAiOauth":{"accessToken":"old","refreshToken":"refresh-1","expiresAt":` +
		jsonNumber(past) + `,"subscriptionType":"max"}}`
	path := writeTempCredentials(t, content)

	resp := `{"access_token":"new-access","refresh_token":"refresh-2","expires_in":3600,"token_type":"Bearer"}`
	srv := newFakeOAuthServer(http.StatusOK, resp)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	require.NoError(t, ensureFreshOAuthToken(context.Background(), path, r, 30*time.Minute))

	creds, err := readCredentials(path)
	require.NoError(t, err)
	assert.Equal(t, "new-access", creds.ClaudeAiOauth.AccessToken)
	assert.Equal(t, "refresh-2", creds.ClaudeAiOauth.RefreshToken)
	assert.Equal(t, "max", creds.ClaudeAiOauth.SubscriptionType,
		"subscriptionType must be preserved across refresh")
	assert.Greater(t, creds.ClaudeAiOauth.ExpiresAt, time.Now().UnixMilli())
}

func TestEnsureFreshOAuthToken_RefreshFails_FileNotMutated(t *testing.T) {
	past := time.Now().Add(-1 * time.Hour).UnixMilli()
	content := `{"claudeAiOauth":{"accessToken":"old","refreshToken":"r","expiresAt":` +
		jsonNumber(past) + `}}`
	path := writeTempCredentials(t, content)
	originalBytes, _ := os.ReadFile(path)

	srv := newFakeOAuthServer(http.StatusUnauthorized, `{"error":"invalid_grant"}`)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	err := ensureFreshOAuthToken(context.Background(), path, r, 30*time.Minute)
	require.Error(t, err)

	// File must be untouched on refresh failure.
	currentBytes, _ := os.ReadFile(path)
	assert.Equal(t, originalBytes, currentBytes,
		"credentials.json must not be modified when refresh fails")
}

func TestEnsureFreshOAuthToken_MissingFile(t *testing.T) {
	srv := newFakeOAuthServer(http.StatusOK, `{}`)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	err := ensureFreshOAuthToken(
		context.Background(),
		filepath.Join(t.TempDir(), "missing.json"),
		r,
		30*time.Minute,
	)
	require.Error(t, err)
}

// jsonNumber formats an int64 as a JSON number literal.
func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Sanity: the OAuth response decoder must tolerate extra fields the server
// might return (e.g., subscription_type, account_uuid, etc.) without erroring.
func TestRefresher_TolerateExtraFields(t *testing.T) {
	resp := `{
		"access_token": "a",
		"refresh_token": "b",
		"expires_in": 100,
		"token_type": "Bearer",
		"scope": "x",
		"subscription_type": "max",
		"account_uuid": "abc",
		"some_future_field": 42
	}`
	srv := newFakeOAuthServer(http.StatusOK, resp)
	defer srv.Close()

	r := newOAuthRefresher(srv.URL, "cid", srv.Client())
	updated, err := r.refresh(context.Background(), oauthClaudeAiOauth{RefreshToken: "old"})
	require.NoError(t, err)
	assert.Equal(t, "a", updated.AccessToken)
}

// Runner.ensureFreshOAuth must skip silently when the credentials file is
// absent — sandbox.go already mounts the file with --ro-bind-try, so absence
// is a tolerated configuration (e.g., user has not yet logged in via claude).
func TestRunnerEnsureFreshOAuth_FileAbsent(t *testing.T) {
	home := t.TempDir() // no ~/.claude/.credentials.json exists here
	r := &Runner{home: home}
	require.NoError(t, r.ensureFreshOAuth(context.Background()))
}

// Sanity: ensure the production refresher targets the documented Claude Code
// OAuth endpoint and client_id (string-wise, not over the network).
func TestDefaultOAuthRefresherConfig(t *testing.T) {
	r := defaultOAuthRefresher(http.DefaultClient)
	assert.True(t, strings.HasPrefix(r.endpoint, "https://platform.claude.com/"),
		"endpoint must point at platform.claude.com (observed in claude binary)")
	assert.Equal(t, "9d1c250a-e61b-44d9-88ed-5944d1962f5e", r.clientID,
		"client_id must match the one embedded in claude binary v2.1.x")
}
