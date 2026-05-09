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
