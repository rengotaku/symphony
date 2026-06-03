package headroom

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew_validation(t *testing.T) {
	t.Run("empty bin", func(t *testing.T) {
		_, err := New(Options{Bin: "  ", Port: 8787})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bin is empty")
	})
	t.Run("port out of range", func(t *testing.T) {
		_, err := New(Options{Bin: "headroom", Port: 0})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "out of range")
	})
	t.Run("ok with defaults", func(t *testing.T) {
		m, err := New(Options{Bin: "headroom proxy", Port: 8787, Mode: "token"})
		require.NoError(t, err)
		assert.Equal(t, defaultReadyTimeout, m.readyTimeout)
		assert.Equal(t, "token", m.Mode())
	})
}

func TestBaseURL(t *testing.T) {
	m, err := New(Options{Bin: "headroom", Port: 9191})
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:9191", m.BaseURL())
}

func TestStart_becomesHealthy(t *testing.T) {
	port := freePort(t)
	m, err := New(Options{
		Bin:          fakeHeadroomCmd(port, 0),
		Port:         port,
		Mode:         "token",
		ReadyTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(m.Stop)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, m.Start(ctx))
	assert.True(t, m.Healthy(), "headroom should be healthy after Start returns")

	// Stop must cleanly terminate the process and leave it unhealthy.
	m.Stop()
	assert.False(t, m.Healthy(), "headroom should be unreachable after Stop")
}

func TestStart_exitsBeforeHealthy(t *testing.T) {
	port := freePort(t)
	// `false` starts then exits non-zero immediately, never serving /livez.
	m, err := New(Options{Bin: "false", Port: port, ReadyTimeout: 2 * time.Second})
	require.NoError(t, err)
	t.Cleanup(m.Stop)

	err = m.Start(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exited before becoming healthy")
}

func TestStart_timeout(t *testing.T) {
	port := freePort(t)
	// `sleep` stays alive but never serves /livez, so readiness must time out.
	m, err := New(Options{Bin: "sleep 30", Port: port, ReadyTimeout: 300 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(m.Stop)

	err = m.Start(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not become healthy")
}

func TestStart_ctxCancel(t *testing.T) {
	port := freePort(t)
	m, err := New(Options{Bin: "sleep 30", Port: port, ReadyTimeout: 10 * time.Second})
	require.NoError(t, err)
	t.Cleanup(m.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = m.Start(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestStop_safeWhenNotStarted(t *testing.T) {
	m, err := New(Options{Bin: "headroom", Port: 8787})
	require.NoError(t, err)
	assert.NotPanics(t, m.Stop)
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)

	cases := map[string]string{
		"headroom":           "headroom",
		"/abs/path/headroom": "/abs/path/headroom",
		"~":                  home,
		"$HOME":              home,
		"~/venv/bin/hr":      home + "/venv/bin/hr",
		"$HOME/venv/bin/hr":  home + "/venv/bin/hr",
	}
	for in, want := range cases {
		got, err := expandHome(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
}

func TestSplitCommand(t *testing.T) {
	argv, err := splitCommand("headroom proxy --port 8787")
	require.NoError(t, err)
	assert.Equal(t, []string{"headroom", "proxy", "--port", "8787"}, argv)

	_, err = splitCommand("   ")
	require.Error(t, err)
}

// freePort allocates and releases a loopback TCP port. There is a small race
// before the spawned process claims it, but the kernel does not immediately
// re-issue the port — adequate for a test.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(Host, "0"))
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

// fakeHeadroomCmd builds a launch command that re-execs this test binary into
// TestHelperProcess, which serves /livez on the given port after warmupMS. The
// helper is triggered by the --headroom-fake-port marker (not an env var) so
// the normal test run of TestHelperProcess is a no-op and never blocks.
func fakeHeadroomCmd(port, warmupMS int) string {
	return fmt.Sprintf("%s -test.run=TestHelperProcess -- --headroom-fake-port=%d --headroom-fake-warmup=%d",
		os.Args[0], port, warmupMS)
}

// TestHelperProcess is not a real test: when invoked with the
// --headroom-fake-port marker it impersonates headroom by serving /livez. A
// normal suite run leaves the marker absent and the function returns instantly.
func TestHelperProcess(t *testing.T) {
	var port, warmup string
	for _, a := range os.Args {
		switch {
		case strings.HasPrefix(a, "--headroom-fake-port="):
			port = strings.TrimPrefix(a, "--headroom-fake-port=")
		case strings.HasPrefix(a, "--headroom-fake-warmup="):
			warmup = strings.TrimPrefix(a, "--headroom-fake-warmup=")
		}
	}
	if port == "" {
		return
	}
	if ms, err := time.ParseDuration(warmup + "ms"); err == nil && ms > 0 {
		time.Sleep(ms)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Addr: net.JoinHostPort(Host, port), Handler: mux}
	// ListenAndServe blocks until the parent kills this process (Stop).
	_ = srv.ListenAndServe()
}
