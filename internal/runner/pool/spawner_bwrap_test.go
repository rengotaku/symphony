package pool

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// stubWorktreeResolver / stubTokenSource satisfy the pool-package-local
// dep interfaces well enough to drive NewBwrapSpawner validation paths.
// Spawn() is not exercised here (it needs bwrap + real claude + a real
// proxy port); those run in the integration tests.
type stubWorktreeResolver struct{}

func (stubWorktreeResolver) Resolve(_ context.Context, _ Key) (string, error) {
	return "/tmp/stub-wt", nil
}

type stubTokenSource struct{}

func (stubTokenSource) Token(_ context.Context) (string, error) { return "tok", nil }

func validBwrapSpawnerConfig() BwrapSpawnerConfig {
	return BwrapSpawnerConfig{
		Cfg:         &config.Config{},
		Home:        "/home/u",
		Worktrees:   stubWorktreeResolver{},
		TokenSource: stubTokenSource{},
	}
}

// TestNewBwrapSpawner_RejectsMissingDeps asserts each required field is
// validated. Reason for separate sub-tests: when a future contributor adds a
// new required field, the failure surfaces against the specific scenario
// rather than a single composite "all missing" assertion.
func TestNewBwrapSpawner_RejectsMissingDeps(t *testing.T) {
	t.Run("cfg nil", func(t *testing.T) {
		c := validBwrapSpawnerConfig()
		c.Cfg = nil
		_, err := NewBwrapSpawner(c)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cfg is nil")
	})

	t.Run("home empty", func(t *testing.T) {
		c := validBwrapSpawnerConfig()
		c.Home = ""
		_, err := NewBwrapSpawner(c)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "home is empty")
	})

	t.Run("worktrees nil", func(t *testing.T) {
		c := validBwrapSpawnerConfig()
		c.Worktrees = nil
		_, err := NewBwrapSpawner(c)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "worktrees resolver is nil")
	})

	t.Run("token source nil", func(t *testing.T) {
		c := validBwrapSpawnerConfig()
		c.TokenSource = nil
		_, err := NewBwrapSpawner(c)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "token source is nil")
	})
}

// TestNewBwrapSpawner_DefaultsProcessLogDir asserts the empty-ProcessLogDir
// case falls back to <Home>/.config/symphony/logs/pool. The default path is
// load-bearing: dispatch's log-aggregation grep relies on it.
func TestNewBwrapSpawner_DefaultsProcessLogDir(t *testing.T) {
	const home = "/home/u"
	c := validBwrapSpawnerConfig()
	c.Home = home
	c.ProcessLogDir = ""
	s, err := NewBwrapSpawner(c)
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Equal(t,
		filepath.Join(home, ".config", "symphony", "logs", "pool"),
		s.cfg.ProcessLogDir,
	)
}

// TestNewBwrapSpawner_PreservesExplicitProcessLogDir asserts a caller-supplied
// path is *not* clobbered by the default. This protects ad-hoc local-debug
// workflows that point ProcessLogDir at /tmp.
func TestNewBwrapSpawner_PreservesExplicitProcessLogDir(t *testing.T) {
	c := validBwrapSpawnerConfig()
	c.ProcessLogDir = "/tmp/custom-pool-logs"
	s, err := NewBwrapSpawner(c)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/custom-pool-logs", s.cfg.ProcessLogDir)
}
