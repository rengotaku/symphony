package cmd

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/bot"
	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/runner/retry"
	"symphony/internal/symphony"
)

// Compile-time assertions that the production types daemon.go hands to
// DispatcherDeps for the `/retry` slash command satisfy the bot
// interfaces. #271 found these were never wired because the assertion
// was implicit (only the dispatcher's nil-check at runtime caught it,
// which produced a 😕 reaction on every retry mention). Keeping the
// assertions explicit means a future refactor that breaks the interface
// shape (e.g. adds a method to bot.StatusFlipper) fails the build of
// `cmd` rather than silently downgrading to "retry path disabled".
var (
	_ bot.RetryStore     = (*metrics.Store)(nil)
	_ bot.RetryScheduler = (*retry.Scheduler)(nil)
	_ bot.StatusFlipper  = (*firstThingProjectUpdater)(nil)
)

// TestBuildPollerForDaemon_SchedulerIsWired verifies that buildPollerForDaemon
// wires a non-nil retry.Scheduler into the Poller. A nil scheduler silently
// disables processFailedForRetry every poll cycle, which was the root cause of
// #192 (auto-retry never firing despite policy/scheduler code being correct).
func TestBuildPollerForDaemon_SchedulerIsWired(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	daemonCfg := &config.Config{
		Runner: config.RunnerConfig{
			Retry: config.RunnerRetry{
				MaxAttempts:  2,
				WindowSecs:   86400,
				MaxPerWindow: 4,
			},
		},
	}

	sched := retry.NewScheduler(store, daemonCfg.Runner.Retry)
	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil, sched,
	)

	assert.True(t, poller.SchedulerEnabled(),
		"daemon poller must have retry scheduler wired; "+
			"a nil scheduler skips processFailedForRetry on every poll cycle")
}

// TestBuildPollerForDaemon_RetryConfigFlowsThrough verifies that non-default
// RunnerRetry values (MaxAttempts, WindowSecs, MaxPerWindow) are accepted
// without error during scheduler construction.
func TestBuildPollerForDaemon_RetryConfigFlowsThrough(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := metrics.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	daemonCfg := &config.Config{
		Runner: config.RunnerConfig{
			Retry: config.RunnerRetry{
				MaxAttempts:  5,
				WindowSecs:   3600,
				MaxPerWindow: 10,
			},
		},
	}

	sched := retry.NewScheduler(store, daemonCfg.Runner.Retry)
	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil, sched,
	)

	assert.True(t, poller.SchedulerEnabled())
}

// TestValidateLoopbackAddr_AcceptsLoopback covers the addrs the daemon's
// /metrics listener must accept. The helper is the same shape as
// internal/web.validateAddr but enforced from the daemon side because the
// metrics listener lives in cmd/daemon.go (#223).
func TestValidateLoopbackAddr_AcceptsLoopback(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1:7118",
		"localhost:7118",
		"[::1]:7118",
	} {
		t.Run(addr, func(t *testing.T) {
			assert.NoError(t, validateLoopbackAddr(addr))
		})
	}
}

// TestValidateLoopbackAddr_RejectsNonLoopback covers the addrs the daemon
// must refuse. 0.0.0.0 and external IPs would expose the scrape endpoint
// off-host — the dashboard's hit-rate panel exposes how often the bot is
// active, which is operationally sensitive and must stay localhost-only
// (mirrors #6's posture for the web UI).
func TestValidateLoopbackAddr_RejectsNonLoopback(t *testing.T) {
	cases := []struct {
		name, addr string
	}{
		{"all-interfaces v4", "0.0.0.0:7118"},
		{"empty host", ":7118"},
		{"external v4", "10.0.0.1:7118"},
		{"garbage host", "not-a-host:7118"},
		{"no port", "127.0.0.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Error(t, validateLoopbackAddr(c.addr))
		})
	}
}
