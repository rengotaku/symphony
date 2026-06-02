package web

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestValidateAddr_AcceptsLoopback(t *testing.T) {
	cases := []string{
		"127.0.0.1:7117",
		"127.0.0.1:0",
		"localhost:8080",
		"[::1]:7117",
	}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			assert.NoError(t, validateAddr(addr))
		})
	}
}

func TestValidateAddr_RejectsAllInterfaces(t *testing.T) {
	cases := []string{
		"0.0.0.0:7117",
		":7117",
		"[::]:7117",
	}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			assert.Error(t, validateAddr(addr))
		})
	}
}

func TestValidateAddr_RejectsExternalIP(t *testing.T) {
	assert.Error(t, validateAddr("192.168.1.1:7117"))
	assert.Error(t, validateAddr("10.0.0.1:7117"))
}

func TestValidateAddr_RejectsMalformed(t *testing.T) {
	assert.Error(t, validateAddr("not-an-addr"))
	assert.Error(t, validateAddr("127.0.0.1"))    // missing port
	assert.Error(t, validateAddr("garbage:7117")) // unresolvable host
}

// TestRun_GracefulShutdown verifies the server starts, accepts a request,
// then exits cleanly when ctx is canceled. Uses a random port to avoid
// collisions with developer-running instances.
func TestRun_GracefulShutdown(t *testing.T) {
	// Reserve a free loopback port. Bind+close so the kernel picks one and
	// we know it was available at this instant; Run will re-bind it.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	cfg := &config.WebConfig{
		Addr:            addr,
		ShutdownTimeout: 2 * time.Second,
		ReadTimeout:     2 * time.Second,
		WriteTimeout:    2 * time.Second,
		IdleTimeout:     5 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, nil)
	}()

	// Wait until /healthz responds. Polls because the goroutine may not have
	// reached ListenAndServe yet.
	url := "http://" + addr + "/healthz"
	deadline := time.Now().Add(3 * time.Second)
	var ok bool
	for time.Now().Before(deadline) {
		resp, err := http.Get(url) //nolint:gosec // test-local URL with reserved port.
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ok = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.True(t, ok, "server did not become ready at %s", url)

	cancel()

	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s of cancel")
	}
}

func TestRun_RejectsInvalidAddr(t *testing.T) {
	cfg := &config.WebConfig{
		Addr:            "0.0.0.0:7117",
		ShutdownTimeout: time.Second,
	}
	err := Run(context.Background(), cfg, nil)
	assert.Error(t, err)
}
