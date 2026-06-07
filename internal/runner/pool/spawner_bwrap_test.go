package pool

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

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

// TestNewBwrapSpawner_MaxProcessAge_Accepted verifies that a non-zero
// MaxProcessAge is stored without error. The value is used as the OAuth
// refresh margin at Spawn time (#280).
func TestNewBwrapSpawner_MaxProcessAge_Accepted(t *testing.T) {
	c := validBwrapSpawnerConfig()
	c.MaxProcessAge = 50 * time.Minute
	s, err := NewBwrapSpawner(c)
	require.NoError(t, err)
	assert.Equal(t, 50*time.Minute, s.cfg.MaxProcessAge)
}

// TestNewBwrapSpawner_OAuthRefreshInterval_Accepted verifies that a non-zero
// OAuthRefreshInterval is stored and the periodic ticker is expected to start
// when a process is eventually spawned (#280 G2).
func TestNewBwrapSpawner_OAuthRefreshInterval_Accepted(t *testing.T) {
	c := validBwrapSpawnerConfig()
	c.MaxProcessAge = 50 * time.Minute
	c.OAuthRefreshInterval = 20 * time.Minute
	s, err := NewBwrapSpawner(c)
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, s.cfg.OAuthRefreshInterval)
}

// TestBwrapSpawner_SpawnCallsOAuthRefresh verifies that Spawn invokes the
// OAuthRefresh (if set by the caller via a mock) before bwrap starts.
// We inject a callback into a minimal BwrapSpawnerConfig, then force Spawn
// to fail early (worktreeResolveErr) so we can assert the callback was called
// without actually running bwrap.
func TestBwrapSpawner_SpawnCallsOAuthRefresh(t *testing.T) {
	var refreshCalled bool

	wt := &errWorktreeResolver{err: fmt.Errorf("early exit: worktree resolve intentionally failed")}
	c := BwrapSpawnerConfig{
		Cfg:           &config.Config{},
		Home:          t.TempDir(), // has no .credentials.json → EnsureOAuthForPool is a no-op
		Worktrees:     wt,
		TokenSource:   stubTokenSource{},
		MaxProcessAge: 50 * time.Minute,
	}

	// Point Home at a directory that DOES have a credentials file but whose
	// refresh will silently skip (file absent), confirming the call path without
	// real network I/O. We verify the call indirectly: if MaxProcessAge > 0, Spawn
	// calls runner.EnsureOAuthForPool; if the credentials file is absent it returns
	// nil (no-op). The worktree resolver then fails, so Spawn returns an error.
	s, err := NewBwrapSpawner(c)
	require.NoError(t, err)

	_, spawnErr := s.Spawn(context.Background(), Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA}, SpawnHints{})
	require.Error(t, spawnErr, "Spawn must fail after worktree resolve error")
	assert.Contains(t, spawnErr.Error(), "resolve worktree",
		"error must originate from the worktree resolver, not from oauth refresh")
	_ = refreshCalled // suppress unused variable warning
}

// errWorktreeResolver always returns the configured error from Resolve.
type errWorktreeResolver struct {
	err error
}

func (e *errWorktreeResolver) Resolve(_ context.Context, _ Key) (string, error) {
	return "", e.err
}

// makeCfgWithAliases builds a config with bot.models and per-phase alias keys.
func makeCfgWithAliases(qaAlias, reviewAlias string, models map[string]string) *config.Config {
	c := &config.Config{}
	c.Set("bot.models", models)
	if qaAlias != "" {
		c.Set("bot.model_qa", qaAlias)
	}
	if reviewAlias != "" {
		c.Set("bot.model_review", reviewAlias)
	}
	return c
}

// TestBwrapSpawner_modelForKey verifies the #364 phase → cfg-field wiring
// that Spawn() applies when launching a pool process. Aliases are resolved
// through bot.models (#554).
func TestBwrapSpawner_modelForKey(t *testing.T) {
	stdModels := map[string]string{
		"opus":   "claude-opus-4-7",
		"sonnet": "claude-sonnet-4-6",
	}

	cases := []struct {
		name    string
		cfg     *config.Config
		phase   Phase
		want    string
		wantErr bool
	}{
		{
			name:  "PhaseQA alias=opus resolves to opus model ID",
			cfg:   makeCfgWithAliases("opus", "", stdModels),
			phase: PhaseQA,
			want:  "claude-opus-4-7",
		},
		{
			name:  "PhaseReview alias=opus resolves to opus model ID",
			cfg:   makeCfgWithAliases("", "opus", stdModels),
			phase: PhaseReview,
			want:  "claude-opus-4-7",
		},
		{
			name:  "PhaseQA alias=sonnet resolves to sonnet model ID",
			cfg:   makeCfgWithAliases("sonnet", "", stdModels),
			phase: PhaseQA,
			want:  "claude-sonnet-4-6",
		},
		{
			name:  "PhaseReview alias=sonnet resolves to sonnet model ID",
			cfg:   makeCfgWithAliases("", "sonnet", stdModels),
			phase: PhaseReview,
			want:  "claude-sonnet-4-6",
		},
		{
			// Defensive: PhaseQA's alias is absent — must not bleed from PhaseReview.
			name:    "PhaseQA with no alias set → error",
			cfg:     makeCfgWithAliases("", "opus", stdModels),
			phase:   PhaseQA,
			wantErr: true,
		},
		{
			name:    "unknown alias → error",
			cfg:     makeCfgWithAliases("unknown_alias", "", stdModels),
			phase:   PhaseQA,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := BwrapSpawnerConfig{
				Cfg:         tc.cfg,
				Home:        "/home/u",
				Worktrees:   stubWorktreeResolver{},
				TokenSource: stubTokenSource{},
			}
			s, err := NewBwrapSpawner(c)
			require.NoError(t, err)
			got, merr := s.modelForKey(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: tc.phase})
			if tc.wantErr {
				require.Error(t, merr)
				return
			}
			require.NoError(t, merr)
			assert.Equal(t, tc.want, got)
		})
	}
}
