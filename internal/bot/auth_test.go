package bot

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// writeTestPEM generates a fresh RSA private key and writes it to a PEM file
// inside t.TempDir(). The path is returned for use as PrivateKeyPath.
func writeTestPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	der := x509.MarshalPKCS1PrivateKey(key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})

	path := filepath.Join(t.TempDir(), "github-app.pem")
	require.NoError(t, os.WriteFile(path, pemBytes, 0o600))
	return path
}

func TestNewClient_Incomplete(t *testing.T) {
	pemPath := writeTestPEM(t)

	cases := []struct {
		name string
		cfg  config.GithubAppConfig
	}{
		{"missing app id", config.GithubAppConfig{InstallationID: 1, PrivateKeyPath: pemPath}},
		{"missing installation id", config.GithubAppConfig{AppID: 1, PrivateKeyPath: pemPath}},
		{"missing private key path", config.GithubAppConfig{AppID: 1, InstallationID: 1}},
		{"all empty", config.GithubAppConfig{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(tc.cfg)
			assert.Nil(t, client)
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrIncomplete), "expected ErrIncomplete, got %v", err)
		})
	}
}

func TestNewClient_BadKeyPath(t *testing.T) {
	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: filepath.Join(t.TempDir(), "does-not-exist.pem"),
	}

	client, err := NewClient(cfg)
	assert.Nil(t, client)
	require.Error(t, err)
}

func TestNewClient_ValidKey(t *testing.T) {
	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: writeTestPEM(t),
	}

	client, err := NewClient(cfg)
	require.NoError(t, err)
	require.NotNil(t, client)

	_, ok := client.Transport.(*ghinstallation.Transport)
	assert.True(t, ok, "Transport should be *ghinstallation.Transport for auto-refresh")
}

// TestNewClient_TokenAutoRefresh verifies that the Transport refreshes the
// installation token when the previous one is (about to be) expired, instead
// of returning a stale token. Two outbound requests against a fake GitHub API
// should trigger two access_tokens fetches because the fake server returns
// tokens that are immediately within the refresh window.
func TestNewClient_TokenAutoRefresh(t *testing.T) {
	var tokenFetches atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/130772748/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		tokenFetches.Add(1)
		// ExpiresAt = now+30s causes ghinstallation's getRefreshTime
		// (= ExpiresAt - 1min) to be in the past, forcing a refresh on
		// the next RoundTrip.
		expires := time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"v1.token-%d","expires_at":%q}`, tokenFetches.Load(), expires)
	})
	mux.HandleFunc("/repos/rengotaku/symphony", func(w http.ResponseWriter, r *http.Request) {
		assert.NotEmpty(t, r.Header.Get("Authorization"), "request should carry installation token")
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	client, err := NewClient(config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: writeTestPEM(t),
	})
	require.NoError(t, err)

	tr := client.Transport.(*ghinstallation.Transport)
	tr.BaseURL = ts.URL

	for i := 0; i < 2; i++ {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/repos/rengotaku/symphony", http.NoBody)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		_ = resp.Body.Close()
	}

	assert.Equal(t, int64(2), tokenFetches.Load(), "near-expired token should be refreshed each round trip")
}

// newTestTokenSource is the rig the InstallationTokenWithMinTTL tests share:
// it stands up a fake /app/installations/{id}/access_tokens that returns a
// token whose `expires_at` field is `now + tokenTTL` (driven by tokenTTL so
// each test can pick "stale" or "fresh"). It returns the source plus a
// pointer to the fetch counter so tests can assert mint behavior.
func newTestTokenSource(t *testing.T, tokenTTL time.Duration) (InstallationTokenSource, *atomic.Int64, *httptest.Server) {
	t.Helper()
	var fetches atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/130772748/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		expires := time.Now().UTC().Add(tokenTTL).Format(time.RFC3339)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"v1.token-%d","expires_at":%q}`, fetches.Load(), expires)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: writeTestPEM(t),
	}
	hc, err := NewClient(cfg)
	require.NoError(t, err)
	tr := hc.Transport.(*ghinstallation.Transport)
	tr.BaseURL = ts.URL

	src, err := NewInstallationTokenSource(hc, cfg)
	require.NoError(t, err)
	return src, &fetches, ts
}

// TestInstallationTokenWithMinTTL_FreshCacheReused: when the cached token has
// well over the requested minRemaining (here: TTL=1h, ask 10m), the source
// must return the cached value and NOT fetch a new one — the whole point of
// the wrapper is to reuse the cached token when it is still safe to do so.
func TestInstallationTokenWithMinTTL_FreshCacheReused(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, time.Hour)

	tok, err := src.InstallationTokenWithMinTTL(t.Context(), 10*time.Minute)
	require.NoError(t, err)
	assert.NotEmpty(t, tok)
	// First call primes the cache → exactly one fetch. No force-mint.
	assert.Equal(t, int64(1), fetches.Load(), "fresh cache should not trigger a force-mint")
}

// TestInstallationTokenWithMinTTL_StaleCacheForcesMint: when the cached token
// has less than minRemaining (TTL=2m, ask 10m), the source must mint a fresh
// token via a NEW transport — fetch count = 2 (1 for the cache prime + 1 for
// the fresh mint).
func TestInstallationTokenWithMinTTL_StaleCacheForcesMint(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, 2*time.Minute)

	tok, err := src.InstallationTokenWithMinTTL(t.Context(), 10*time.Minute)
	require.NoError(t, err)
	assert.NotEmpty(t, tok)
	assert.Equal(t, int64(2), fetches.Load(), "stale cache must trigger a fresh mint via a new transport")
}

// TestInstallationTokenWithMinTTL_BoundaryAboveThreshold: 10m+1s of TTL is
// "fresh enough" — the cached token must be returned without a force-mint.
// This locks down the >= side of the comparison, which is what the spec
// (#76) calls out as the safety floor.
func TestInstallationTokenWithMinTTL_BoundaryAboveThreshold(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, 10*time.Minute+time.Second)

	_, err := src.InstallationTokenWithMinTTL(t.Context(), 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, int64(1), fetches.Load(), "TTL just above threshold should NOT trigger a fresh mint")
}

// TestInstallationTokenWithMinTTL_BoundaryBelowThreshold: 10m-1s of TTL is
// "too stale" — the source must force-mint. Pairs with the
// AboveThreshold case to assert the exact `>=` boundary semantics.
func TestInstallationTokenWithMinTTL_BoundaryBelowThreshold(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, 10*time.Minute-time.Second)

	_, err := src.InstallationTokenWithMinTTL(t.Context(), 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, int64(2), fetches.Load(), "TTL just below threshold MUST trigger a fresh mint")
}

// TestInstallationTokenWithMinTTL_PlainTokenStillCached confirms that a
// force-mint does NOT poison the original transport's cache — calling the
// plain InstallationToken() right after a force-mint must NOT trigger an
// additional fetch on the cached transport. The whole reason we mint via a
// fresh transport is to leave the host-side http.Client's cache intact.
func TestInstallationTokenWithMinTTL_PlainTokenStillCached(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, time.Hour)

	_, err := src.InstallationTokenWithMinTTL(t.Context(), 10*time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(1), fetches.Load())

	_, err = src.InstallationToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(1), fetches.Load(), "plain InstallationToken should reuse the cache, not refetch")
}

// TestForceFreshInstallationToken_AlwaysMints verifies that
// ForceFreshInstallationToken always creates a new transport and mints a
// fresh token regardless of whether the cache is still valid. A cached token
// with 1-hour TTL (far above any threshold) must NOT be reused — we want
// fetch count = 2: 1 prime from the WithMinTTL warmup call + 1 fresh mint.
func TestForceFreshInstallationToken_AlwaysMints(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, time.Hour)

	// Warm the cache so the cached transport has a valid token.
	_, err := src.InstallationTokenWithMinTTL(t.Context(), time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(1), fetches.Load(), "precondition: cache primed with one fetch")

	// ForceFreshInstallationToken must bypass the cache and always mint fresh.
	tok, err := src.ForceFreshInstallationToken(t.Context())
	require.NoError(t, err)
	assert.NotEmpty(t, tok)
	assert.Equal(t, int64(2), fetches.Load(),
		"ForceFreshInstallationToken must mint via a new transport even when cache is valid")
}

// TestForceFreshInstallationToken_CacheUntouched confirms that calling
// ForceFreshInstallationToken does not disturb the cached transport: a
// subsequent InstallationToken() call must still return the cached value
// without an additional fetch (the host-side http.Client cache is preserved).
func TestForceFreshInstallationToken_CacheUntouched(t *testing.T) {
	src, fetches, _ := newTestTokenSource(t, time.Hour)

	_, err := src.InstallationTokenWithMinTTL(t.Context(), time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(1), fetches.Load())

	_, err = src.ForceFreshInstallationToken(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(2), fetches.Load())

	// Plain InstallationToken must still hit the cache, not fetch again.
	_, err = src.InstallationToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(2), fetches.Load(),
		"ForceFreshInstallationToken must not poison the cached transport")
}

// TestNewInstallationTokenSource_RejectsMissingConfig guards the
// developer-side invariant: a daemon that builds the source with empty App
// coords cannot force-mint, so we fail at construction rather than at the
// next refresh-deadline.
func TestNewInstallationTokenSource_RejectsMissingConfig(t *testing.T) {
	cfg := config.GithubAppConfig{
		AppID:          3652608,
		InstallationID: 130772748,
		PrivateKeyPath: writeTestPEM(t),
	}
	hc, err := NewClient(cfg)
	require.NoError(t, err)

	cases := []struct {
		name string
		cfg  config.GithubAppConfig
	}{
		{"missing app id", config.GithubAppConfig{InstallationID: 1, PrivateKeyPath: cfg.PrivateKeyPath}},
		{"missing installation id", config.GithubAppConfig{AppID: 1, PrivateKeyPath: cfg.PrivateKeyPath}},
		{"missing key path", config.GithubAppConfig{AppID: 1, InstallationID: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, err := NewInstallationTokenSource(hc, tc.cfg)
			assert.Nil(t, src)
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrIncomplete), "expected ErrIncomplete, got %v", err)
		})
	}
}
