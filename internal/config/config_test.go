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
	assert.Equal(t, "development", cfg.GetString("app_env"))
	assert.Equal(t, "info", cfg.GetString("log_level"))
	assert.Equal(t, 30*time.Second, cfg.GetDuration("poller.interval"))
	assert.Equal(t, ProjectID, cfg.GetString("project_id"))
	assert.Equal(t, StatusFieldID, cfg.GetString("status_field_id"))
	assert.Equal(t, 30*time.Minute, cfg.GetDuration("runner.claude_timeout"))
	assert.Equal(t, 5*time.Minute, cfg.GetDuration("runner.idle_timeout"))
	assert.Equal(t, 15*time.Minute, cfg.GetDuration("runner.tool_idle_timeout"))
	assert.Equal(t, 30*time.Second, cfg.GetDuration("runner.heartbeat_check_interval"))
	assert.Equal(t, 10*time.Minute, cfg.GetDuration("runner.rate_limit_max_wait"))
	assert.Equal(t, 10*time.Minute, cfg.GetDuration("runner.ci_push_grace"))
	assert.Equal(t, 3, cfg.GetInt("runner.stop_max_attempts"))
	assert.Equal(t, 10, cfg.GetInt("runner.pattern_explore_window"))
	assert.Equal(t, 5, cfg.GetInt("runner.pattern_explore_min_match"))
	assert.Equal(t, 5, cfg.GetInt("runner.context_comment_limit"))
	assert.Equal(t, 1000, cfg.GetInt("runner.context_comment_body_max_chars"))
	assert.Equal(t, 200, cfg.GetInt("runner.context_related_body_max_chars"))
	assert.Equal(t, 3, cfg.GetInt("symphony.max_concurrent_runs"))
}

func TestLoad_FromEnv(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "my-token")
	t.Setenv("APP_ENV", "production")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("SYMPHONY_POLL_INTERVAL", "1m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "production", cfg.GetString("app_env"))
	assert.Equal(t, "debug", cfg.GetString("log_level"))
	assert.Equal(t, time.Minute, cfg.GetDuration("poller.interval"))
}

func TestLoad_MissingToken(t *testing.T) {
	require.NoError(t, os.Unsetenv("GH_CLASSIC_TOKEN"))

	_, err := Load(context.Background())

	assert.Error(t, err)
}

func TestLoad_FromTomlFile(t *testing.T) {
	tmp := t.TempDir()
	require.NoError(t, os.MkdirAll(tmp+"/.config/symphony", 0o755))
	require.NoError(t, os.WriteFile(tmp+"/.config/symphony/config.toml", []byte("[poller]\ninterval = \"2m\"\n"), 0o644))
	t.Setenv("HOME", tmp)
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_POLL_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 2*time.Minute, cfg.GetDuration("poller.interval"), "should read interval from config.toml")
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
	assert.Equal(t, 10*time.Second, cfg.GetDuration("poller.interval"), "env var should override toml")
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
	assert.Equal(t, 45*time.Minute, cfg.GetDuration("runner.claude_timeout"))
	assert.Equal(t, 10*time.Minute, cfg.GetDuration("runner.idle_timeout"))
	assert.Equal(t, 20*time.Minute, cfg.GetDuration("runner.tool_idle_timeout"))
	assert.Equal(t, time.Minute, cfg.GetDuration("runner.heartbeat_check_interval"))
	assert.Equal(t, 15*time.Minute, cfg.GetDuration("runner.rate_limit_max_wait"))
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
	assert.Equal(t, 45*time.Minute, cfg.GetDuration("runner.claude_timeout"))
	assert.Equal(t, 10*time.Minute, cfg.GetDuration("runner.idle_timeout"))
	assert.Equal(t, 20*time.Minute, cfg.GetDuration("runner.tool_idle_timeout"))
	assert.Equal(t, time.Minute, cfg.GetDuration("runner.heartbeat_check_interval"))
	assert.Equal(t, 15*time.Minute, cfg.GetDuration("runner.rate_limit_max_wait"))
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
	assert.Equal(t, 7*time.Minute, cfg.GetDuration("runner.idle_timeout"), "env var should override toml")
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
	assert.Equal(t, []string{"go/pkg/mod", ".cache/go-build", "custom/cache"}, cfg.GetStringSlice("sandbox.cache_dirs"))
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
	assert.Equal(t, []string{".claude/CLAUDE.md", ".claude/rules", ".config/mise"}, cfg.GetStringSlice("sandbox.ro_binds"))
}

func TestLoad_SandboxRoBinds_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetStringSlice("sandbox.ro_binds"), "RoBinds should be empty when not configured")
}

func TestLoad_SandboxCacheDirs_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetStringSlice("sandbox.cache_dirs"), "CacheDirs should be empty (caller uses built-in defaults)")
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
	assert.Equal(t, []string{"~/Workspace", "~/projects"}, cfg.GetStringSlice("sandbox.mise_trusted_config_paths"))
}

func TestLoad_SandboxMiseTrustedConfigPaths_DefaultWhenAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetStringSlice("sandbox.mise_trusted_config_paths"), "MiseTrustedConfigPaths should be empty when not configured")
}

func TestLoad_GithubAppFromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_GITHUB_APP_ID", "3652608")
	t.Setenv("SYMPHONY_GITHUB_INSTALLATION_ID", "130772748")
	t.Setenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH", "/etc/symphony/github-app.pem")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, int64(3652608), cfg.GetInt64("github_app.app_id"))
	assert.Equal(t, int64(130772748), cfg.GetInt64("github_app.installation_id"))
	assert.Equal(t, "/etc/symphony/github-app.pem", cfg.GetString("github_app.private_key_path"))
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
	assert.Equal(t, int64(3652608), cfg.GetInt64("github_app.app_id"))
	assert.Equal(t, int64(130772748), cfg.GetInt64("github_app.installation_id"))
	assert.Equal(t, "~/.config/symphony/github-app.pem", cfg.GetString("github_app.private_key_path"))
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
	assert.Equal(t, int64(999), cfg.GetInt64("github_app.app_id"), "env should override toml")
	assert.Equal(t, int64(888), cfg.GetInt64("github_app.installation_id"), "env should override toml")
	assert.Equal(t, "/from/env.pem", cfg.GetString("github_app.private_key_path"), "env should override toml")
}

func TestLoad_GithubAppOptional(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_INSTALLATION_ID"))
	require.NoError(t, os.Unsetenv("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH"))

	cfg, err := Load(context.Background())

	require.NoError(t, err, "Load must succeed without GitHub App config (Projects v2 fallback)")
	assert.Zero(t, cfg.GetInt64("github_app.app_id"))
	assert.Zero(t, cfg.GetInt64("github_app.installation_id"))
	assert.Empty(t, cfg.GetString("github_app.private_key_path"))
}

func TestLoad_BotDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ENABLED"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_POLL_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.False(t, cfg.GetBool("bot.enabled"), "bot must be off by default to preserve existing behavior")
	assert.Equal(t, 60*time.Second, cfg.GetDuration("bot.interval"))
}

func TestLoad_BotFromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ENABLED", "true")
	t.Setenv("SYMPHONY_BOT_POLL_INTERVAL", "2m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.True(t, cfg.GetBool("bot.enabled"))
	assert.Equal(t, 2*time.Minute, cfg.GetDuration("bot.interval"))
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
	assert.True(t, cfg.GetBool("bot.enabled"))
	assert.Equal(t, 90*time.Second, cfg.GetDuration("bot.interval"))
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
	assert.False(t, cfg.GetBool("bot.enabled"), "env should override toml")
	assert.Equal(t, 15*time.Second, cfg.GetDuration("bot.interval"), "env should override toml")
}

func TestLoad_BotMentionAliases_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_MENTION_ALIASES"))
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_NAME"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"symphony"}, cfg.GetStringSlice("bot.mention_aliases"))
	assert.Empty(t, cfg.GetString("bot.bot_name"), "no default — daemon validates when bot is enabled")
}

func TestLoad_BotMentionAliases_FromEnvCSV(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_MENTION_ALIASES", "symphony,s")
	t.Setenv("SYMPHONY_BOT_NAME", "symphony-bot-rengotaku")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"symphony", "s"}, cfg.GetStringSlice("bot.mention_aliases"))
	assert.Equal(t, "symphony-bot-rengotaku", cfg.GetString("bot.bot_name"))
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
	assert.Equal(t, []string{"symphony", "s"}, cfg.GetStringSlice("bot.mention_aliases"))
	assert.Equal(t, "symphony-bot-rengotaku", cfg.GetString("bot.bot_name"))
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
	assert.Equal(t, []string{"from-env-1", "from-env-2"}, cfg.GetStringSlice("bot.mention_aliases"), "env should override toml")
	assert.Equal(t, "from-env-bot", cfg.GetString("bot.bot_name"), "env should override toml")
}

// TestLoad_GHBotToken_Default verifies that bot.bot_token is empty when
// GH_BOT_TOKEN is not set — missing bot token falls back to gh_classic_token
// at call time via StartCommentToken(), so existing deployments see no
// behavior change.
func TestLoad_GHBotToken_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("GH_BOT_TOKEN"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetString("bot.bot_token"), "must be empty by default — start comment falls back to gh_classic_token")
}

func TestLoad_GHBotToken_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "classic-tok")
	t.Setenv("GH_BOT_TOKEN", "github_pat_bot_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_bot_fromenv", cfg.GetString("bot.bot_token"))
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
	assert.Equal(t, "github_pat_bot_fromtoml", cfg.GetString("bot.bot_token"))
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
	assert.Equal(t, "github_pat_bot_fromenv", cfg.GetString("bot.bot_token"), "env should override toml")
}

// TestStartCommentToken_FallsBackToClassicToken verifies the fallback contract:
// when bot.bot_token is empty (not configured), StartCommentToken returns
// gh_classic_token so deployments that have not yet set up a bot PAT continue
// to post the start comment as before.
func TestStartCommentToken_FallsBackToClassicToken(t *testing.T) {
	cfg := &Config{}
	cfg.Set("gh_classic_token", "classic-token")
	cfg.Set("bot.bot_token", "")

	assert.Equal(t, "classic-token", cfg.StartCommentToken(),
		"StartCommentToken must fall back to gh_classic_token when bot.bot_token is empty")
}

// TestStartCommentToken_UsesBotToken verifies that when bot.bot_token is set, it is
// used instead of gh_classic_token so the start comment is posted by the bot account.
func TestStartCommentToken_UsesBotToken(t *testing.T) {
	cfg := &Config{}
	cfg.Set("gh_classic_token", "classic-token")
	cfg.Set("bot.bot_token", "bot-pat-token")

	assert.Equal(t, "bot-pat-token", cfg.StartCommentToken(),
		"StartCommentToken must return bot.bot_token when set")
}

func TestLoad_BotTimeout_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_TIMEOUT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Zero(t, cfg.GetDuration("bot.timeout"), "BotTimeout must be zero when not configured — caller falls back to DefaultBotTimeout")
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
	assert.Equal(t, 10*time.Minute, cfg.GetDuration("bot.timeout"))
}

func TestLoad_BotTimeout_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_TIMEOUT", "15m")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 15*time.Minute, cfg.GetDuration("bot.timeout"))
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
	assert.Equal(t, 20*time.Minute, cfg.GetDuration("bot.timeout"), "env should override toml")
}

func TestLoad_SandboxBotPAT_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_SANDBOX_BOT_PAT"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetString("bot.sandbox_pat"), "must be empty by default so the sandbox falls back to the #76 installation token")
}

func TestLoad_SandboxBotPAT_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_SANDBOX_BOT_PAT", "github_pat_fromenv")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "github_pat_fromenv", cfg.GetString("bot.sandbox_pat"))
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
	assert.Equal(t, "github_pat_fromtoml", cfg.GetString("bot.sandbox_pat"))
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
	assert.Equal(t, "github_pat_fromenv", cfg.GetString("bot.sandbox_pat"), "env should override toml")
}

func TestLoad_BotAllowedAuthors_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_ALLOWED_AUTHORS"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Empty(t, cfg.GetStringSlice("bot.allowed_authors"), "no default — internal/bot resolves to repo owner at filter time")
}

func TestLoad_BotAllowedAuthors_FromEnvCSV(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_ALLOWED_AUTHORS", "alice,bob")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{"alice", "bob"}, cfg.GetStringSlice("bot.allowed_authors"))
}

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
	assert.Equal(t, []string{"alice", "bob"}, cfg.GetStringSlice("bot.allowed_authors"))
}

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
	assert.Equal(t, []string{"alice", "bob"}, cfg.GetStringSlice("bot.allowed_authors"), "env should override toml")
}

func TestLoad_BotModels_Defaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	models := cfg.GetStringMap("bot.models")
	assert.Equal(t, "claude-opus-4-7", models["opus"])
	assert.Equal(t, "claude-sonnet-4-6", models["sonnet"])
	assert.Equal(t, []string{"opus", "sonnet"}, cfg.BotModelAliases())
}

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
	models := cfg.GetStringMap("bot.models")
	assert.Equal(t, "claude-opus-future", models["opus"], "toml override should win")
	assert.Equal(t, "claude-sonnet-4-6", models["sonnet"], "default should survive when not overridden")
}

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
	models := cfg.GetStringMap("bot.models")
	_, has := models["opus"]
	assert.False(t, has, "empty TOML value should delete the alias")
	assert.Equal(t, []string{"sonnet"}, cfg.BotModelAliases())
}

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
	assert.Equal(t, 0, cfg.GetInt("bot.qa_max_turns_per_window"), "unset per-mode override must remain zero")
	assert.Equal(t, int64(0), cfg.GetInt64("bot.qa_token_cap_input"))
	assert.Equal(t, int64(0), cfg.GetInt64("bot.qa_token_cap_output"))
	assert.Equal(t, 0, cfg.GetInt("bot.issue_ops_max_turns_per_window"))
	assert.Equal(t, int64(0), cfg.GetInt64("bot.issue_ops_token_cap_input"))
	assert.Equal(t, int64(0), cfg.GetInt64("bot.issue_ops_token_cap_output"))
	assert.Equal(t, 0, cfg.GetInt("bot.pr_ops_max_turns_per_window"))
	assert.Equal(t, int64(0), cfg.GetInt64("bot.pr_ops_token_cap_input"))
	assert.Equal(t, int64(0), cfg.GetInt64("bot.pr_ops_token_cap_output"))
}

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
	assert.Equal(t, 7, cfg.GetInt("bot.qa_max_turns_per_window"))
	assert.Equal(t, int64(111), cfg.GetInt64("bot.qa_token_cap_input"))
	assert.Equal(t, int64(222), cfg.GetInt64("bot.qa_token_cap_output"))
	assert.Equal(t, 8, cfg.GetInt("bot.issue_ops_max_turns_per_window"))
	assert.Equal(t, int64(333), cfg.GetInt64("bot.issue_ops_token_cap_input"))
	assert.Equal(t, int64(444), cfg.GetInt64("bot.issue_ops_token_cap_output"))
	assert.Equal(t, 9, cfg.GetInt("bot.pr_ops_max_turns_per_window"))
	assert.Equal(t, int64(555), cfg.GetInt64("bot.pr_ops_token_cap_input"))
	assert.Equal(t, int64(666), cfg.GetInt64("bot.pr_ops_token_cap_output"))
}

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
	assert.Equal(t, 7, cfg.GetInt("bot.qa_max_turns_per_window"))
	assert.Equal(t, int64(111), cfg.GetInt64("bot.qa_token_cap_input"))
	assert.Equal(t, int64(222), cfg.GetInt64("bot.qa_token_cap_output"))
	assert.Equal(t, 8, cfg.GetInt("bot.issue_ops_max_turns_per_window"))
	assert.Equal(t, int64(333), cfg.GetInt64("bot.issue_ops_token_cap_input"))
	assert.Equal(t, int64(444), cfg.GetInt64("bot.issue_ops_token_cap_output"))
	assert.Equal(t, 9, cfg.GetInt("bot.pr_ops_max_turns_per_window"))
	assert.Equal(t, int64(555), cfg.GetInt64("bot.pr_ops_token_cap_input"))
	assert.Equal(t, int64(666), cfg.GetInt64("bot.pr_ops_token_cap_output"))
}

func TestLoad_RunnerInvalidTomlFallsBack(t *testing.T) {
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
	assert.Equal(t, 30*time.Minute, cfg.GetDuration("runner.claude_timeout"), "invalid toml -> env default")
	assert.Equal(t, 5*time.Minute, cfg.GetDuration("runner.idle_timeout"), "0s -> env default")
	assert.Equal(t, 15*time.Minute, cfg.GetDuration("runner.tool_idle_timeout"), "negative -> env default")
}

func TestLoad_BotFetchInterval_Default(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	require.NoError(t, os.Unsetenv("SYMPHONY_BOT_FETCH_INTERVAL"))

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Zero(t, cfg.GetDuration("bot.fetch_interval"), "BotFetchInterval must be zero when unset — caller falls back to BotPollInterval")
}

func TestLoad_BotFetchInterval_FromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "tok")
	t.Setenv("SYMPHONY_BOT_FETCH_INTERVAL", "30s")

	cfg, err := Load(context.Background())

	require.NoError(t, err)
	assert.Equal(t, 30*time.Second, cfg.GetDuration("bot.fetch_interval"))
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
	assert.Equal(t, 30*time.Second, cfg.GetDuration("bot.fetch_interval"))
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
	assert.Equal(t, 20*time.Second, cfg.GetDuration("bot.fetch_interval"), "env should override toml")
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
		{"abc12345", "abc12345"},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, StatusName(tc.in))
		})
	}
}

func TestLoad_PhaseModelDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_QA"))
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_REVIEW"))
	require.NoError(t, os.Unsetenv("SYMPHONY_MODEL_IMPL"))

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	// Defaults are now alias values, not raw model IDs (#554).
	assert.Equal(t, "opus", cfg.GetString("bot.model_qa"), "QA pool must default to alias 'opus'")
	assert.Equal(t, "opus", cfg.GetString("bot.model_review"), "Review pool must default to alias 'opus'")
	assert.Equal(t, "sonnet", cfg.GetString("bot.model_impl"), "Impl spawn must default to alias 'sonnet'")
}

func TestLoad_PhaseModelEnvOverride(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	// Env vars now carry alias keys, not raw model IDs (#554).
	t.Setenv("SYMPHONY_MODEL_QA", "sonnet")
	t.Setenv("SYMPHONY_MODEL_REVIEW", "sonnet")
	t.Setenv("SYMPHONY_MODEL_IMPL", "opus")

	cfg, err := Load(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "sonnet", cfg.GetString("bot.model_qa"))
	assert.Equal(t, "sonnet", cfg.GetString("bot.model_review"))
	assert.Equal(t, "opus", cfg.GetString("bot.model_impl"))
}
