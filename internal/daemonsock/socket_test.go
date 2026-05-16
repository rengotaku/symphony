package daemonsock

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubSource is a deterministic TokenSource for unit-testing the socket
// server. Tests pre-set Token / Err on it and assert handler behaviour.
type stubSource struct {
	Token string
	Err   error
}

func (s *stubSource) InstallationTokenWithMinTTL(_ context.Context, _ time.Duration) (string, error) {
	if s.Err != nil {
		return "", s.Err
	}
	return s.Token, nil
}

func TestDefaultSocketPath_HonorsEnvOverride(t *testing.T) {
	t.Setenv("SYMPHONY_SOCKET_PATH", "/tmp/symphony-test.sock")
	p, err := DefaultSocketPath()
	require.NoError(t, err)
	assert.Equal(t, "/tmp/symphony-test.sock", p)
}

func TestDefaultSocketPath_Default(t *testing.T) {
	t.Setenv("SYMPHONY_SOCKET_PATH", "")
	t.Setenv("HOME", "/home/fixture")
	p, err := DefaultSocketPath()
	require.NoError(t, err)
	assert.Equal(t, "/home/fixture/.config/symphony/daemon.sock", p)
}

// TestServer_ServesTokenAndShutsDownGracefully drives the full server
// roundtrip: start, fetch a token, cancel the ctx, observe the socket file
// is removed. This is the happy-path proof for #99 Phase 2.
func TestServer_ServesTokenAndShutsDownGracefully(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "daemon.sock")
	src := &stubSource{Token: "ghs_fixture"}

	srv, err := NewServer(sockPath, src)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	tok, err := FetchToken(context.Background(), sockPath)
	require.NoError(t, err)
	assert.Equal(t, "ghs_fixture", tok)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down in 5s")
	}

	// Socket file must be removed on graceful shutdown so the next
	// daemon start does not collide with a stale path.
	_, statErr := os.Stat(sockPath)
	require.Error(t, statErr)
	assert.True(t, os.IsNotExist(statErr), "socket should be gone, stat err=%v", statErr)
}

// TestServer_RejectsNonGet exercises the small attack surface the socket
// exposes — anything other than GET /token should 405. This is mostly a
// guard against future contributors adding side-effectful endpoints
// without thinking about Unix-socket exposure.
func TestServer_RejectsNonGet(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "daemon.sock")
	srv, err := NewServer(sockPath, &stubSource{Token: "ghs_x"})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx) }()

	httpc := newUnixHTTPClient(sockPath)
	resp, err := httpc.Post("http://unix/token", "application/json", nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
}

// TestServer_PropagatesSourceError ensures a backend mint failure is
// surfaced as a 500 with the error body — so debugging "why does
// `symphony clone` fail" surfaces the underlying ghinstallation error
// (e.g. missing private key) rather than a generic 500.
func TestServer_PropagatesSourceError(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "daemon.sock")
	src := &stubSource{Err: errors.New("mint failed for test")}
	srv, err := NewServer(sockPath, src)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx) }()

	_, err = FetchToken(context.Background(), sockPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mint failed for test")
}

// TestFetchToken_MissingSocket_DegradesToNotExist documents the contract
// the CLI's resolveCLIToken relies on: a missing socket file is a
// "daemon not running" signal that wraps os.ErrNotExist, not a raw unix
// connect error.
func TestFetchToken_MissingSocket_DegradesToNotExist(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "no-such.sock")
	_, err := FetchToken(context.Background(), sockPath)
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist, "FetchToken must wrap os.ErrNotExist for missing socket")
}

// newUnixHTTPClient returns an http.Client that dials the given Unix
// socket. The host portion of the URL is ignored — callers use
// "http://unix/..." for clarity.
func newUnixHTTPClient(sockPath string) *http.Client {
	d := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}
