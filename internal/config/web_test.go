package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clearWebEnv unsets every SYMPHONY_WEB_* env var so a test that asserts
// "defaults apply" cannot be contaminated by the caller's shell environment.
func clearWebEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"SYMPHONY_WEB_ADDR",
		"SYMPHONY_WEB_SHUTDOWN_TIMEOUT",
		"SYMPHONY_WEB_READ_TIMEOUT",
		"SYMPHONY_WEB_WRITE_TIMEOUT",
		"SYMPHONY_WEB_IDLE_TIMEOUT",
	} {
		require.NoError(t, os.Unsetenv(k))
	}
}

func TestLoadWeb_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	clearWebEnv(t)

	cfg, err := LoadWeb(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:7117", cfg.Addr)
	assert.Equal(t, 10*time.Second, cfg.ShutdownTimeout)
	assert.Equal(t, 10*time.Second, cfg.ReadTimeout)
	assert.Equal(t, 10*time.Second, cfg.WriteTimeout)
	assert.Equal(t, 60*time.Second, cfg.IdleTimeout)
}

func TestLoadWeb_EnvOverride(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SYMPHONY_WEB_ADDR", "127.0.0.1:9090")
	t.Setenv("SYMPHONY_WEB_SHUTDOWN_TIMEOUT", "30s")

	cfg, err := LoadWeb(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9090", cfg.Addr)
	assert.Equal(t, 30*time.Second, cfg.ShutdownTimeout)
}

func TestLoadWeb_TomlOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearWebEnv(t)

	cfgDir := filepath.Join(home, ".config", "symphony")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	tomlContent := `
[web]
addr = "127.0.0.1:8080"
shutdown_timeout = "20s"
read_timeout = "5s"
write_timeout = "5s"
idle_timeout = "30s"
`
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o600))

	cfg, err := LoadWeb(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:8080", cfg.Addr)
	assert.Equal(t, 20*time.Second, cfg.ShutdownTimeout)
	assert.Equal(t, 5*time.Second, cfg.ReadTimeout)
	assert.Equal(t, 5*time.Second, cfg.WriteTimeout)
	assert.Equal(t, 30*time.Second, cfg.IdleTimeout)
}

func TestLoadWeb_EnvBeatsToml(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearWebEnv(t)
	t.Setenv("SYMPHONY_WEB_ADDR", "127.0.0.1:6060")

	cfgDir := filepath.Join(home, ".config", "symphony")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	tomlContent := `
[web]
addr = "127.0.0.1:8080"
`
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(tomlContent), 0o600))

	cfg, err := LoadWeb(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:6060", cfg.Addr, "env should beat TOML")
}

func TestLoadWeb_DoesNotRequireGitHubCredentials(t *testing.T) {
	// The whole point of LoadWeb being separate from Load: web subcommand
	// must boot without GH_CLASSIC_TOKEN / SYMPHONY_SANDBOX_PAT.
	t.Setenv("HOME", t.TempDir())
	clearWebEnv(t)
	require.NoError(t, os.Unsetenv("GH_CLASSIC_TOKEN"))
	require.NoError(t, os.Unsetenv("SYMPHONY_SANDBOX_PAT"))

	_, err := LoadWeb(context.Background())

	assert.NoError(t, err)
}
