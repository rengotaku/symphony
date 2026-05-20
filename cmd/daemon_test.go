package cmd

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/symphony"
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

	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil,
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

	poller := buildPollerForDaemon(
		context.Background(), store, daemonCfg,
		nil, nil, symphony.NewState(), nil, nil, nil,
	)

	assert.True(t, poller.SchedulerEnabled())
}
