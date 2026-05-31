package config

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── detectDevMode ────────────────────────────────────────────────────────────

func TestDetectDevMode_GoTest(t *testing.T) {
	// testing.Testing() is always true during go test.
	assert.True(t, detectDevMode(), "devMode must be true during go test (testing.Testing() == true)")
}

func TestDetectDevMode_SymphonyEnvDev(t *testing.T) {
	// SYMPHONY_ENV=dev activates devMode independent of testing.Testing().
	t.Setenv("SYMPHONY_ENV", "dev")
	assert.True(t, detectDevMode())
}

// ── loadCore sets devMode ────────────────────────────────────────────────────

func TestLoadCore_DevModeAutoDetected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	assert.True(t, cfg.devMode, "loadCore must set devMode=true when running under go test")
}

// ── checkRegistered: nil/empty receiver is safe ──────────────────────────────

func TestCheckRegistered_NilReceiver_NoOp(t *testing.T) {
	var cfg *Config
	assert.NotPanics(t, func() { cfg.GetString("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetBool("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetInt("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetInt64("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetDuration("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetStringSlice("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetIntSlice("unregistered.key") })
	assert.NotPanics(t, func() { cfg.GetStringMap("unregistered.key") })
}

func TestCheckRegistered_NilRaw_NoOp(t *testing.T) {
	cfg := &Config{} // raw == nil, devMode == false
	assert.NotPanics(t, func() { cfg.GetString("unregistered.key") })
}

// ── checkRegistered: dev mode panics on unregistered key ────────────────────

func TestCheckRegistered_DevMode_Panics(t *testing.T) {
	cfg := &Config{raw: make(map[string]any), devMode: true}

	assert.Panics(t, func() { cfg.GetString("no.such.key") })
	assert.Panics(t, func() { cfg.GetBool("no.such.key") })
	assert.Panics(t, func() { cfg.GetInt("no.such.key") })
	assert.Panics(t, func() { cfg.GetInt64("no.such.key") })
	assert.Panics(t, func() { cfg.GetDuration("no.such.key") })
	assert.Panics(t, func() { cfg.GetStringSlice("no.such.key") })
	assert.Panics(t, func() { cfg.GetIntSlice("no.such.key") })
	assert.Panics(t, func() { cfg.GetStringMap("no.such.key") })
}

func TestCheckRegistered_DevMode_PanicMessage(t *testing.T) {
	cfg := &Config{raw: make(map[string]any), devMode: true}

	defer func() {
		r := recover()
		require.NotNil(t, r, "must panic")
		msg, ok := r.(string)
		require.True(t, ok, "panic value must be a string")
		assert.Contains(t, msg, "typo.key", "panic message must include the offending key")
		assert.Contains(t, msg, "Schema", "panic message must mention Schema")
	}()
	cfg.GetString("typo.key")
}

// ── checkRegistered: prod mode warns + zero value ────────────────────────────

func withWarnCapture(t *testing.T) (restore func(), captured *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})
	orig := slog.Default()
	slog.SetDefault(slog.New(h))
	return func() { slog.SetDefault(orig) }, &buf
}

func TestCheckRegistered_ProdMode_WarnAndZeroValue(t *testing.T) {
	restore, buf := withWarnCapture(t)
	defer restore()

	cfg := &Config{raw: make(map[string]any)} // devMode defaults to false (prod mode)

	assert.Equal(t, "", cfg.GetString("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")
	assert.Contains(t, buf.String(), "no.such.key")

	buf.Reset()
	assert.False(t, cfg.GetBool("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Equal(t, 0, cfg.GetInt("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Equal(t, int64(0), cfg.GetInt64("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Zero(t, cfg.GetDuration("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Nil(t, cfg.GetStringSlice("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Nil(t, cfg.GetIntSlice("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")

	buf.Reset()
	assert.Nil(t, cfg.GetStringMap("no.such.key"))
	assert.Contains(t, buf.String(), "unregistered key")
}

// ── checkRegistered: registered key — no panic, no warn ─────────────────────

func TestCheckRegistered_RegisteredKey_NoPanicNoWarn(t *testing.T) {
	restore, buf := withWarnCapture(t)
	defer restore()

	cfg := &Config{raw: make(map[string]any), devMode: true}
	cfg.raw["app_env"] = "development"

	assert.NotPanics(t, func() { cfg.GetString("app_env") })
	assert.Empty(t, buf.String(), "no warning must be emitted for a registered key")
}

// ── Load via go test automatically detects devMode ──────────────────────────

func TestLoad_DevModeDetectedViaGoTest_PanicsOnUnregisteredKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())
	require.NoError(t, err)
	require.True(t, cfg.devMode, "prerequisite: devMode must be true under go test")

	assert.Panics(t, func() { cfg.GetString("not.in.schema") },
		"Load() under go test must return a devMode Config that panics on unregistered keys")
}

// ── SYMPHONY_ENV=dev activates devMode (integration) ────────────────────────

func TestLoad_SymphonyEnvDev_ActivatesDevMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_ENV", "dev")

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	assert.True(t, cfg.devMode, "SYMPHONY_ENV=dev must activate devMode")
}

// ── os.Unsetenv("SYMPHONY_ENV") does not suppress devMode under go test ──────

func TestDetectDevMode_EnvUnset_StillTrueUnderGoTest(t *testing.T) {
	require.NoError(t, os.Unsetenv("SYMPHONY_ENV"))
	// testing.Testing() is true in go test regardless of SYMPHONY_ENV.
	assert.True(t, detectDevMode())
}
