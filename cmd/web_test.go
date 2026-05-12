package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebCmd_HelpText inspects the webCmd() command directly rather than
// running `--help` through the root command. Running `--help` leaves cobra
// in a state where subsequent tests on the same rootCmd see the persistent
// help flag still set; isolating to a fresh cmd avoids that pollution.
func TestWebCmd_HelpText(t *testing.T) {
	c := webCmd()

	assert.Equal(t, "web", c.Use)
	assert.Contains(t, c.Short, "web UI")
	assert.Contains(t, c.Long, "127.0.0.1")
	assert.Contains(t, c.Long, "localhost-only")

	addr := c.Flags().Lookup("addr")
	require.NotNil(t, addr, "--addr flag must be defined")
	assert.Equal(t, "127.0.0.1:7117", addr.DefValue)

	shutdown := c.Flags().Lookup("shutdown-timeout")
	require.NotNil(t, shutdown, "--shutdown-timeout flag must be defined")
	assert.Equal(t, "10s", shutdown.DefValue)
}

func TestWebCmd_RejectsNonLoopbackAddr(t *testing.T) {
	_, _, err := runRoot(t, "web", "--addr", "0.0.0.0:7117")

	require.Error(t, err)
	assert.True(t,
		strings.Contains(err.Error(), "loopback") ||
			strings.Contains(err.Error(), "all interfaces"),
		"error should mention loopback / all-interfaces enforcement, got: %v", err)
}

func TestWebCmd_BypassesPersistentPreRun(t *testing.T) {
	// `symphony web` must not require GH_CLASSIC_TOKEN / SYMPHONY_SANDBOX_PAT
	// since the web UI runs without GitHub credentials. Force unset to prove
	// the bypass: web.Run rejects 0.0.0.0 in validateAddr (NOT a config.Load
	// "GH_CLASSIC_TOKEN required" error from envconfig).
	t.Setenv("GH_CLASSIC_TOKEN", "")
	t.Setenv("SYMPHONY_SANDBOX_PAT", "")

	_, _, err := runRoot(t, "web", "--addr", "0.0.0.0:7117")

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "GH_CLASSIC_TOKEN")
}
