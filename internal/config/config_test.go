package config

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_Defaults(t *testing.T) {
	// Use an empty temp HOME so no config.toml is loaded and env defaults apply.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	require.NoError(t, os.Unsetenv("APP_ENV"))
	require.NoError(t, os.Unsetenv("LOG_LEVEL"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_CLAUDE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_IDLE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_CI_PUSH_GRACE"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_STOP_MAX_ATTEMPTS"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "development", cfg.AppEnv)
	assert.Equal(t, "info", cfg.LogLevel)
	assert.Equal(t, 30*time.Second, cfg.PollInterval)
	assert.Equal(t, ProjectID, cfg.ProjectID)
	assert.Equal(t, StatusFieldID, cfg.StatusFieldID)
	// Runner thresholds default to the legacy hard-coded values so behavior
	// is unchanged when neither env nor toml are set.
	assert.Equal(t, 30*time.Minute, cfg.Runner.ClaudeTimeout)
	assert.Equal(t, 5*time.Minute, cfg.Runner.IdleTimeout)
	assert.Equal(t, 15*time.Minute, cfg.Runner.ToolIdleTimeout)
	assert.Equal(t, 30*time.Second, cfg.Runner.HeartbeatCheckInterval)
	assert.Equal(t, 10*time.Minute, cfg.Runner.RateLimitMaxWait)
	assert.Equal(t, 10*time.Minute, cfg.Runner.CIPushGrace)
	assert.Equal(t, 3, cfg.Runner.StopMaxAttempts)
	assert.Equal(t, 10, cfg.Runner.PatternExploreWindow)
	assert.Equal(t, 5, cfg.Runner.PatternExploreMinMatch)
	assert.Equal(t, 5, cfg.Runner.ContextCommentLimit)
	assert.Equal(t, 1000, cfg.Runner.ContextCommentBodyMaxChars)
	assert.Equal(t, 200, cfg.Runner.ContextRelatedBodyMaxChars)
	assert.Equal(t, 3, cfg.MaxConcurrentRuns)
}

func TestLoad_FromEnv(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "my-token")
	t.Setenv("APP_ENV", "production")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("SYMPHONY_POLL_INTERVAL", "1m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "production", cfg.AppEnv)
	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, time.Minute, cfg.PollInterval)
}

func TestLoad_MissingToken(t *testing.T) {
	require.NoError(t, os.Unsetenv("GH_CLASSIC_TOKEN"))

	_, err := Load(context.Background())

	assert.Error(t, err)
}

func TestLoad_FromTomlFile(t *testing.T) {
	// Override $HOME to a temp dir so config.toml is isolated.
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte("[poller]\ninterval = \"2m\"\n"), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_POLL_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 2*time.Minute, cfg.PollInterval, "should read interval from config.toml")
}

func TestLoad_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte("[poller]\ninterval = \"5m\"\n"), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_POLL_INTERVAL", "10s")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, cfg.PollInterval, "env var should override toml")
}

func TestLoad_RunnerFromEnv(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_RUNNER_CLAUDE_TIMEOUT", "45m")
	t.Setenv("SYMPHONY_RUNNER_IDLE_TIMEOUT", "10m")
	t.Setenv("SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT", "20m")
	t.Setenv("SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL", "1m")
	t.Setenv("SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT", "15m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 45*time.Minute, cfg.Runner.ClaudeTimeout)
	assert.Equal(t, 10*time.Minute, cfg.Runner.IdleTimeout)
	assert.Equal(t, 20*time.Minute, cfg.Runner.ToolIdleTimeout)
	assert.Equal(t, time.Minute, cfg.Runner.HeartbeatCheckInterval)
	assert.Equal(t, 15*time.Minute, cfg.Runner.RateLimitMaxWait)
}

func TestLoad_RunnerFromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[runner]
claude_timeout = "45m"
idle_timeout = "10m"
tool_idle_timeout = "20m"
heartbeat_check_interval = "1m"
rate_limit_max_wait = "15m"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_CLAUDE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_IDLE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 45*time.Minute, cfg.Runner.ClaudeTimeout)
	assert.Equal(t, 10*time.Minute, cfg.Runner.IdleTimeout)
	assert.Equal(t, 20*time.Minute, cfg.Runner.ToolIdleTimeout)
	assert.Equal(t, time.Minute, cfg.Runner.HeartbeatCheckInterval)
	assert.Equal(t, 15*time.Minute, cfg.Runner.RateLimitMaxWait)
}

func TestLoad_RunnerEnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[runner]
idle_timeout = "1h"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_RUNNER_IDLE_TIMEOUT", "7m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 7*time.Minute, cfg.Runner.IdleTimeout, "env var should override toml")
}

func TestLoad_SandboxCacheDirsFromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[sandbox]
cache_dirs = ["go/pkg/mod", ".cache/go-build", "custom/cache"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"go/pkg/mod", ".cache/go-build", "custom/cache"}, cfg.Sandbox.CacheDirs)
}

func TestLoad_SandboxRoBindsFromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[sandbox]
ro_binds = [".claude/CLAUDE.md", ".claude/rules", ".config/mise"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{".claude/CLAUDE.md", ".claude/rules", ".config/mise"}, cfg.Sandbox.RoBinds)
}

func TestLoad_SandboxRoBinds_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.Sandbox.RoBinds, "RoBinds should be empty when not configured")
}

func TestLoad_SandboxCacheDirs_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.Sandbox.CacheDirs, "CacheDirs should be empty (caller uses built-in defaults)")
}

func TestLoad_SandboxMiseTrustedConfigPathsFromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[sandbox]
mise_trusted_config_paths = ["~/Workspace", "~/projects"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"~/Workspace", "~/projects"}, cfg.Sandbox.MiseTrustedConfigPaths)
}

func TestLoad_SandboxMiseTrustedConfigPaths_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.Sandbox.MiseTrustedConfigPaths, "MiseTrustedConfigPaths should be empty when not configured")
}

func TestLoad_GithubAppFromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_GITHUB_APP_ID", "3652608")
	t.Setenv("SYMPHONY_GITHUB_INSTALLATION_ID", "130772748")
	t.Setenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH", "/etc/symphony/github-app.pem")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, int64(3652608), cfg.GithubApp.AppID)
	assert.Equal(t, int64(130772748), cfg.GithubApp.InstallationID)
	assert.Equal(t, "/etc/symphony/github-app.pem", cfg.GithubApp.PrivateKeyPath)
}

func TestLoad_GithubAppFromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[github_app]
app_id = 3652608
installation_id = 130772748
private_key_path = "~/.config/symphony/github-app.pem"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_INSTALLATION_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, int64(3652608), cfg.GithubApp.AppID)
	assert.Equal(t, int64(130772748), cfg.GithubApp.InstallationID)
	assert.Equal(t, "~/.config/symphony/github-app.pem", cfg.GithubApp.PrivateKeyPath)
}

func TestLoad_GithubAppEnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[github_app]
app_id = 1
installation_id = 2
private_key_path = "/from/toml.pem"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_GITHUB_APP_ID", "999")
	t.Setenv("SYMPHONY_GITHUB_INSTALLATION_ID", "888")
	t.Setenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH", "/from/env.pem")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, int64(999), cfg.GithubApp.AppID, "env should override toml")
	assert.Equal(t, int64(888), cfg.GithubApp.InstallationID, "env should override toml")
	assert.Equal(t, "/from/env.pem", cfg.GithubApp.PrivateKeyPath, "env should override toml")
}

func TestLoad_GithubAppOptional(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_INSTALLATION_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH"))

	cfg, err := Load(context.Background())

	require.NoError(t, err, "Load must succeed without GitHub App config (Projects v2 fallback)")
	assert.Zero(t, cfg.GithubApp.AppID)
	assert.Zero(t, cfg.GithubApp.InstallationID)
	assert.Empty(t, cfg.GithubApp.PrivateKeyPath)
}

func TestLoad_BotDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ENABLED"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_POLL_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.False(t, cfg.BotEnabled, "bot must be off by default to preserve existing behavior")
	assert.Equal(t, 60*time.Second, cfg.BotPollInterval)
}

func TestLoad_BotFromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ENABLED", "true")
	t.Setenv("SYMPHONY_BOT_POLL_INTERVAL", "2m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.True(t, cfg.BotEnabled)
	assert.Equal(t, 2*time.Minute, cfg.BotPollInterval)
}

func TestLoad_BotFromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
enabled = true
interval = "90s"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ENABLED"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_POLL_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.True(t, cfg.BotEnabled)
	assert.Equal(t, 90*time.Second, cfg.BotPollInterval)
}

func TestLoad_BotEnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
enabled = true
interval = "5m"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ENABLED", "false")
	t.Setenv("SYMPHONY_BOT_POLL_INTERVAL", "15s")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.False(t, cfg.BotEnabled, "env should override toml")
	assert.Equal(t, 15*time.Second, cfg.BotPollInterval, "env should override toml")
}

func TestLoad_BotMentionAliases_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_MENTION_ALIASES"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_NAME"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"symphony"}, cfg.BotMentionAliases)
	assert.Empty(t, cfg.BotName, "no default — daemon validates when bot is enabled")
}

func TestLoad_BotMentionAliases_FromEnvCSV(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_MENTION_ALIASES", "symphony,s")
	t.Setenv("SYMPHONY_BOT_NAME", "symphony-bot-rengotaku")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"symphony", "s"}, cfg.BotMentionAliases)
	assert.Equal(t, "symphony-bot-rengotaku", cfg.BotName)
}

func TestLoad_BotMentionAliases_FromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
mention_aliases = ["symphony", "s"]
bot_name = "symphony-bot-rengotaku"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_MENTION_ALIASES"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_NAME"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"symphony", "s"}, cfg.BotMentionAliases)
	assert.Equal(t, "symphony-bot-rengotaku", cfg.BotName)
}

func TestLoad_BotMentionAliases_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
mention_aliases = ["from-toml"]
bot_name = "from-toml-bot"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_MENTION_ALIASES", "from-env-1,from-env-2")
	t.Setenv("SYMPHONY_BOT_NAME", "from-env-bot")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"from-env-1", "from-env-2"}, cfg.BotMentionAliases, "env should override toml")
	assert.Equal(t, "from-env-bot", cfg.BotName, "env should override toml")
}

// TestLoad_GHBotToken_Default verifies that GHBotToken is empty when
// GH_BOT_TOKEN is not set — missing bot token falls back to GHClassicToken
// at call time via StartCommentToken(), so existing deployments see no
// behavior change.
func TestLoad_GHBotToken_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("GH_BOT_TOKEN"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GHBotToken, "must be empty by default — start comment falls back to GHClassicToken")
}

func TestLoad_GHBotToken_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "classic-tok")
	t.Setenv("GH_BOT_TOKEN", "github_pat_bot_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_bot_fromenv", cfg.GHBotToken)
}

func TestLoad_GHBotToken_FromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nbot_token = \"github_pat_bot_fromtoml\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "classic-tok")
	require.NoError(t, os.Unsetenv("GH_BOT_TOKEN"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_bot_fromtoml", cfg.GHBotToken)
}

func TestLoad_GHBotToken_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nbot_token = \"github_pat_bot_fromtoml\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "classic-tok")
	t.Setenv("GH_BOT_TOKEN", "github_pat_bot_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_bot_fromenv", cfg.GHBotToken, "env should override toml")
}

// TestStartCommentToken_FallsBackToClassicToken verifies the fallback contract:
// when GHBotToken is empty (not configured), StartCommentToken returns GHClassicToken
// so deployments that have not yet set up a bot PAT continue to post the start
// comment as before.
func TestStartCommentToken_FallsBackToClassicToken(t *testing.T) {
	cfg := &Config{
		GHClassicToken: "classic-token",
		GHBotToken:     "",
	}

	assert.Equal(t, "classic-token", cfg.StartCommentToken(),
		"StartCommentToken must fall back to GHClassicToken when GHBotToken is empty")
}

// TestStartCommentToken_UsesBotToken verifies that when GHBotToken is set, it is
// used instead of GHClassicToken so the start comment is posted by the bot account.
func TestStartCommentToken_UsesBotToken(t *testing.T) {
	cfg := &Config{
		GHClassicToken: "classic-token",
		GHBotToken:     "bot-pat-token",
	}

	assert.Equal(t, "bot-pat-token", cfg.StartCommentToken(),
		"StartCommentToken must return GHBotToken when set")
}

// TestLoad_BotAllowedAuthors_Default asserts there is no built-in
// allowlist value — the resolution-time fallback to repo owner is the
// fail-secure default (#75) and lives in internal/bot, not in config.
func TestLoad_BotTimeout_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_TIMEOUT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Zero(t, cfg.BotTimeout, "BotTimeout must be zero when not configured — caller falls back to DefaultBotTimeout")
}

func TestLoad_BotTimeout_FromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\ntimeout = \"10m\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_TIMEOUT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 10*time.Minute, cfg.BotTimeout)
}

func TestLoad_BotTimeout_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_TIMEOUT", "15m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 15*time.Minute, cfg.BotTimeout)
}

func TestLoad_BotTimeout_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\ntimeout = \"10m\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_TIMEOUT", "20m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, cfg.BotTimeout, "env should override toml")
}

func TestLoad_SandboxBotPAT_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_SANDBOX_BOT_PAT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.SandboxBotPAT, "must be empty by default so the sandbox falls back to the #76 installation token")
}

func TestLoad_SandboxBotPAT_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_SANDBOX_BOT_PAT", "github_pat_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_fromenv", cfg.SandboxBotPAT)
}

func TestLoad_SandboxBotPAT_FromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nsandbox_pat = \"github_pat_fromtoml\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_SANDBOX_BOT_PAT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_fromtoml", cfg.SandboxBotPAT)
}

func TestLoad_SandboxBotPAT_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nsandbox_pat = \"github_pat_fromtoml\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_SANDBOX_BOT_PAT", "github_pat_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_fromenv", cfg.SandboxBotPAT, "env should override toml")
}

func TestLoad_BotAllowedAuthors_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ALLOWED_AUTHORS"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.BotAllowedAuthors, "no default — internal/bot resolves to repo owner at filter time")
}

// TestLoad_BotAllowedAuthors_FromEnvCSV verifies the env override path
// (CSV-parsed, used by operators who already manage other bot env vars).
func TestLoad_BotAllowedAuthors_FromEnvCSV(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ALLOWED_AUTHORS", "alice,bob")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"alice", "bob"}, cfg.BotAllowedAuthors)
}

// TestLoad_BotAllowedAuthors_FromTomlFile verifies the [bot]
// allowed_authors TOML key is honored.
func TestLoad_BotAllowedAuthors_FromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
allowed_authors = ["alice", "bob"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ALLOWED_AUTHORS"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"alice", "bob"}, cfg.BotAllowedAuthors)
}

// TestLoad_BotAllowedAuthors_EnvOverridesToml confirms env wins over toml,
// matching the precedence rule the rest of [bot] config follows. The
// issue's DoD calls this out explicitly.
func TestLoad_BotAllowedAuthors_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
allowed_authors = ["from-toml"]
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ALLOWED_AUTHORS", "alice,bob")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"alice", "bob"}, cfg.BotAllowedAuthors, "env should override toml")
}

// TestLoad_BotModels_Defaults asserts the built-in opus/sonnet aliases
// are present even without any TOML override, so the bot trigger
// `@symphony:opus` works on a vanilla install.
func TestLoad_BotModels_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "claude-opus-4-7", cfg.BotModels["opus"])
	assert.Equal(t, "claude-sonnet-4-6", cfg.BotModels["sonnet"])
	assert.Equal(t, []string{"opus", "sonnet"}, cfg.BotModelAliases())
}

// TestLoad_BotModels_TomlOverride confirms a user-supplied [bot.models]
// entry overrides the built-in default for that alias and that other
// defaults survive the merge.
func TestLoad_BotModels_TomlOverride(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot.models]
opus = "claude-opus-future"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "claude-opus-future", cfg.BotModels["opus"], "toml override should win")
	assert.Equal(t, "claude-sonnet-4-6", cfg.BotModels["sonnet"], "default should survive when not overridden")
}

// TestLoad_BotModels_TomlEmptyDeletes is an escape hatch: setting an
// alias to "" in TOML removes it from the map, which lets operators
// disable an alias entirely (mention `@symphony:opus` becomes a noop
// reject).
func TestLoad_BotModels_TomlEmptyDeletes(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot.models]
opus = ""
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	_, has := cfg.BotModels["opus"]
	assert.False(t, has, "empty TOML value should delete the alias")
	assert.Equal(t, []string{"sonnet"}, cfg.BotModelAliases())
}

// TestLoad_BotPerModeCaps_Defaults asserts the per-mode override fields
// (#60) stay zero when neither env nor toml provide a value. Zero is the
// sentinel the dispatcher reads as "fall back to the mode-agnostic cap",
// so the existing `max_turns_per_window` knob still drives every mode by
// default — the back-compat guarantee in #60's acceptance criteria.
func TestLoad_BotPerModeCaps_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	for _, k := range []string{
		"SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_QA_TOKEN_CAP_INPUT", "SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT",
		"SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT", "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT",
		"SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT", "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT",
	} {
		require.NoError(t, os.Unsetenv(k))
	}

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 0, cfg.BotQAMaxTurnsPerWindow, "unset per-mode override must remain zero")
	assert.Equal(t, int64(0), cfg.BotQATokenCapInput)
	assert.Equal(t, int64(0), cfg.BotQATokenCapOutput)
	assert.Equal(t, 0, cfg.BotIssueOpsMaxTurnsPerWindow)
	assert.Equal(t, int64(0), cfg.BotIssueOpsTokenCapInput)
	assert.Equal(t, int64(0), cfg.BotIssueOpsTokenCapOutput)
	assert.Equal(t, 0, cfg.BotPROpsMaxTurnsPerWindow)
	assert.Equal(t, int64(0), cfg.BotPROpsTokenCapInput)
	assert.Equal(t, int64(0), cfg.BotPROpsTokenCapOutput)
}

// TestLoad_BotPerModeCaps_FromEnv confirms each per-mode override is
// wired to its own env var so an operator can tighten one mode without
// touching the others.
func TestLoad_BotPerModeCaps_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW", "7")
	t.Setenv("SYMPHONY_BOT_QA_TOKEN_CAP_INPUT", "111")
	t.Setenv("SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT", "222")
	t.Setenv("SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW", "8")
	t.Setenv("SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT", "333")
	t.Setenv("SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT", "444")
	t.Setenv("SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW", "9")
	t.Setenv("SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT", "555")
	t.Setenv("SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT", "666")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 7, cfg.BotQAMaxTurnsPerWindow)
	assert.Equal(t, int64(111), cfg.BotQATokenCapInput)
	assert.Equal(t, int64(222), cfg.BotQATokenCapOutput)
	assert.Equal(t, 8, cfg.BotIssueOpsMaxTurnsPerWindow)
	assert.Equal(t, int64(333), cfg.BotIssueOpsTokenCapInput)
	assert.Equal(t, int64(444), cfg.BotIssueOpsTokenCapOutput)
	assert.Equal(t, 9, cfg.BotPROpsMaxTurnsPerWindow)
	assert.Equal(t, int64(555), cfg.BotPROpsTokenCapInput)
	assert.Equal(t, int64(666), cfg.BotPROpsTokenCapOutput)
}

// TestLoad_BotPerModeCaps_FromTomlFile mirrors the env test for TOML so
// operators can pin per-mode caps via config.toml without exporting nine
// new env vars in their service unit.
func TestLoad_BotPerModeCaps_FromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[bot]
qa_max_turns_per_window = 7
qa_token_cap_input = 111
qa_token_cap_output = 222
issue_ops_max_turns_per_window = 8
issue_ops_token_cap_input = 333
issue_ops_token_cap_output = 444
pr_ops_max_turns_per_window = 9
pr_ops_token_cap_input = 555
pr_ops_token_cap_output = 666
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	for _, k := range []string{
		"SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_QA_TOKEN_CAP_INPUT", "SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT",
		"SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT", "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT",
		"SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW", "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT", "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT",
	} {
		require.NoError(t, os.Unsetenv(k))
	}

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 7, cfg.BotQAMaxTurnsPerWindow)
	assert.Equal(t, int64(111), cfg.BotQATokenCapInput)
	assert.Equal(t, int64(222), cfg.BotQATokenCapOutput)
	assert.Equal(t, 8, cfg.BotIssueOpsMaxTurnsPerWindow)
	assert.Equal(t, int64(333), cfg.BotIssueOpsTokenCapInput)
	assert.Equal(t, int64(444), cfg.BotIssueOpsTokenCapOutput)
	assert.Equal(t, 9, cfg.BotPROpsMaxTurnsPerWindow)
	assert.Equal(t, int64(555), cfg.BotPROpsTokenCapInput)
	assert.Equal(t, int64(666), cfg.BotPROpsTokenCapOutput)
}

func TestLoad_RunnerInvalidTomlFallsBack(t *testing.T) {
	// Negative / zero / unparseable values are silently ignored so the env
	// default remains in place. This protects against accidental misconfig.
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := `
[runner]
claude_timeout = "not-a-duration"
idle_timeout = "0s"
tool_idle_timeout = "-5m"
`
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_CLAUDE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_IDLE_TIMEOUT"))
	require.NoError(t, os.Unsetenv("SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, cfg.Runner.ClaudeTimeout, "invalid toml -> env default")
	assert.Equal(t, 5*time.Minute, cfg.Runner.IdleTimeout, "0s -> env default")
	assert.Equal(t, 15*time.Minute, cfg.Runner.ToolIdleTimeout, "negative -> env default")
}

func TestLoad_BotFetchInterval_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_FETCH_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Zero(t, cfg.BotFetchInterval, "BotFetchInterval must be zero when unset — caller falls back to BotPollInterval")
}

func TestLoad_BotFetchInterval_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_FETCH_INTERVAL", "30s")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, cfg.BotFetchInterval)
}

func TestLoad_BotFetchInterval_FromToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nfetch_interval = \"30s\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_FETCH_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, cfg.BotFetchInterval)
}

func TestLoad_BotFetchInterval_EnvOverridesToml(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	tomlBody := "[bot]\nfetch_interval = \"45s\"\n"
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte(tomlBody), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_FETCH_INTERVAL", "20s")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 20*time.Second, cfg.BotFetchInterval, "env should override toml")
}

func TestStatusName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{StatusBacklog, "Backlog"},
		{StatusDiscussion, "Discussion"},
		{StatusTasks, "Tasks"},
		{StatusReady, "Ready"},
		{StatusInProgress, "In progress"},
		{StatusInReview, "In review"},
		{StatusDone, "Done"},
		{StatusFailed, "Failed"},
		// Unknown IDs (typo or custom override) fall through to the raw value
		// — the UI then surfaces the discrepancy instead of swallowing it.
		{"abc12345", "abc12345"},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, StatusName(tc.in))
		})
	}
}

// TestLoad_PhaseModelDefaults verifies #364: QA and Review pool phases default
// to opus, Impl autonomous spawn defaults to sonnet, when no env override is set.
func TestLoad_PhaseModelDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_QA"))
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_REVIEW"))
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_IMPL"))

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "claude-opus-4-7", cfg.ModelQA, "QA pool must default to opus")
	assert.Equal(t, "claude-opus-4-7", cfg.ModelReview, "Review pool must default to opus")
	assert.Equal(t, "claude-sonnet-4-6", cfg.ModelImpl, "Impl spawn must default to sonnet")
}

// TestLoad_PhaseModelEnvOverride verifies that SYMPHONY_MODEL_* env vars
// override the defaults, e.g. to downgrade QA pool from opus to sonnet.
func TestLoad_PhaseModelEnvOverride(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	t.Setenv("SYMPHONY_MODEL_QA", "claude-sonnet-4-6")
	t.Setenv("SYMPHONY_MODEL_REVIEW", "claude-sonnet-4-6")
	t.Setenv("SYMPHONY_MODEL_IMPL", "claude-opus-4-7")

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "claude-sonnet-4-6", cfg.ModelQA)
	assert.Equal(t, "claude-sonnet-4-6", cfg.ModelReview)
	assert.Equal(t, "claude-opus-4-7", cfg.ModelImpl)
}
