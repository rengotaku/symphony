// Package config loads runtime configuration from environment and config file.
package config

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/sethvargo/go-envconfig"
)

const (
	ProjectID     = "PVT_kwHOADGAFs4BWfYu"
	StatusFieldID = "PVTSSF_lAHOADGAFs4BWfYuzhRzN14"

	StatusBacklog    = "132beccd"
	StatusDiscussion = "4cc7ec45"
	StatusTasks      = "ecacfb03"
	StatusReady      = "61e5a76f"
	StatusInProgress = "9df55632"
	StatusInReview   = "5f7caced"
	StatusDone       = "efec2bce"
	StatusFailed     = "4d0d86c3"
	// StatusCommands is the Project v2 Status option ID for "Commands" —
	// the dedicated bucket for command-board issues (#354). Items in this
	// status reply to mentions but are excluded from the implementation
	// flow (BacklogRocket / Tasks / Ready flip) so a permanent
	// command-board issue does not get a skip-tasks marker inserted or
	// its status flipped to Ready.
	StatusCommands = "e205d492"
)

// statusNames maps each Project v2 Status option ID to its human-readable
// label. Used by event recorders and the Issues page so timeline rows show
// "Ready → In progress" instead of "61e5a76f → 9df55632". Override IDs are
// not in this map by design: operators who customize SYMPHONY_STATUS_*_ID
// see the raw ID, which is the right cue that their config doesn't match
// the canonical project.
var statusNames = map[string]string{
	StatusBacklog:    "Backlog",
	StatusDiscussion: "Discussion",
	StatusTasks:      "Tasks",
	StatusReady:      "Ready",
	StatusInProgress: "In progress",
	StatusInReview:   "In review",
	StatusDone:       "Done",
	StatusFailed:     "Failed",
	StatusCommands:   "Commands",
}

// StatusName returns the human-readable label for a Project v2 Status
// option ID. Unknown IDs (including custom overrides) pass through
// untouched so the UI surfaces the discrepancy rather than masking it.
func StatusName(id string) string {
	if name, ok := statusNames[id]; ok {
		return name
	}
	return id
}

// Config holds runtime configuration for symphony.
type Config struct {
	AppEnv         string        `env:"APP_ENV,default=development"`
	LogLevel       string        `env:"LOG_LEVEL,default=info"`
	GHClassicToken string        `env:"GH_CLASSIC_TOKEN,required"`
	PollInterval   time.Duration `env:"SYMPHONY_POLL_INTERVAL,default=30s"`
	ProjectID      string        `env:"SYMPHONY_PROJECT_ID,default=PVT_kwHOADGAFs4BWfYu"`
	StatusFieldID  string        `env:"SYMPHONY_STATUS_FIELD_ID,default=PVTSSF_lAHOADGAFs4BWfYuzhRzN14"`
	// StatusDiscussionID is the Project v2 Status option ID for "Discussion".
	// Override via SYMPHONY_STATUS_DISCUSSION_ID when the board uses a different ID.
	StatusDiscussionID string `env:"SYMPHONY_STATUS_DISCUSSION_ID,default=4cc7ec45"`
	// StatusTasksID is the Project v2 Status option ID for "Tasks".
	// Override via SYMPHONY_STATUS_TASKS_ID when the board uses a different ID.
	StatusTasksID string `env:"SYMPHONY_STATUS_TASKS_ID,default=ecacfb03"`
	// StatusReadyID is the Project v2 Status option ID for "Ready".
	// Override via SYMPHONY_STATUS_READY_ID when the board uses a different ID.
	StatusReadyID string `env:"SYMPHONY_STATUS_READY_ID,default=61e5a76f"`
	// StatusCommandBoardID is the Project v2 Status option ID for
	// "Commands" — the dedicated bucket for command-board issues (#354).
	// Items in this status participate in mention dispatch (comment
	// polling) but are excluded from the implementation flow
	// (BacklogRocket / Tasks / Ready flip), so a permanent command-board
	// issue stays in scope without acquiring a skip-tasks marker or
	// being flipped to Ready. Override via
	// SYMPHONY_STATUS_COMMAND_BOARD_ID when the board uses a different ID;
	// unset / empty falls back to the canonical e205d492.
	StatusCommandBoardID string `env:"SYMPHONY_STATUS_COMMAND_BOARD_ID,default=e205d492"`
	// BotEnabled gates the GitHub bot feature (issue/PR mention reply).
	// Default is off so existing users see no behavior change; flip on once
	// GithubApp credentials are configured.
	BotEnabled bool `env:"SYMPHONY_BOT_ENABLED,default=false"`
	// BotPollInterval controls how often the bot poller hits Project v2 for
	// Backlog/In Review items. Independent from the main PollInterval
	// because the bot's scope is wider but its work is lighter.
	BotPollInterval time.Duration `env:"SYMPHONY_BOT_POLL_INTERVAL,default=60s"`
	// BotReactionInterval controls how often the DB item pollers (backlog_rocket,
	// ready_rocket, ready_flip, comment_polling) read from
	// bot_project_items. These goroutines only do SQLite SELECTs — no GitHub API
	// calls — so a shorter interval (e.g. 30s) does not affect the GraphQL rate
	// limit. When unset (zero), falls back to BotPollInterval for backward compat.
	// Override via SYMPHONY_BOT_REACTION_INTERVAL or [bot] reaction_interval in config.toml.
	BotReactionInterval time.Duration `env:"SYMPHONY_BOT_REACTION_INTERVAL"`
	// BotFetchInterval controls how often the fetch_items goroutine hits
	// GitHub GraphQL (FetchItems). When zero (unset), it falls back to
	// BotPollInterval so existing deployments see no behaviour change.
	// Set via SYMPHONY_BOT_FETCH_INTERVAL or [bot] fetch_interval in
	// config.toml to run GitHub polling faster than the DB-item pollers.
	BotFetchInterval time.Duration `env:"SYMPHONY_BOT_FETCH_INTERVAL"`
	// BotMaxConcurrentRuns caps the number of concurrent mention Handle calls
	// the worker pool may execute in parallel per tick. Default 3 is safe for
	// small-scale deployments; raise when Claude API rate limits and SQLite
	// write throughput allow. Env: SYMPHONY_BOT_MAX_CONCURRENT_RUNS.
	BotMaxConcurrentRuns int `env:"SYMPHONY_BOT_MAX_CONCURRENT_RUNS,default=3"`
	// BotCooldown is the minimum gap between two Q&A responses on the same
	// thread (#21 — guards against rapid-fire human or runaway bot loops).
	BotCooldown time.Duration `env:"SYMPHONY_BOT_COOLDOWN,default=60s"`
	// BotMaxTurnsPerWindow caps the number of Q&A turns the bot will issue
	// per thread inside BotTurnWindow. When exceeded, the dispatcher
	// drops the mention and posts a one-off warning (#21).
	BotMaxTurnsPerWindow int `env:"SYMPHONY_BOT_MAX_TURNS_PER_WINDOW,default=20"`
	// BotTurnWindow is the rolling window over which BotMaxTurnsPerWindow
	// applies. The default 24h matches the spec; shorten under load tests.
	BotTurnWindow time.Duration `env:"SYMPHONY_BOT_TURN_WINDOW,default=24h"`
	// BotTokenCapInput / BotTokenCapOutput are the per-thread token caps
	// that freeze the conversation once exhausted (#21). 500k / 100k were
	// chosen so an average Q&A turn (~5k input, ~1k output, see
	// install/config.toml for derivation) yields ~100 turns / 100 turns
	// before the cap fires — comfortably above the turn-count cap.
	BotTokenCapInput  int64 `env:"SYMPHONY_BOT_TOKEN_CAP_INPUT,default=500000"`
	BotTokenCapOutput int64 `env:"SYMPHONY_BOT_TOKEN_CAP_OUTPUT,default=100000"`
	// Per-mode cap overrides (#60). Each defaults to 0; when non-positive
	// the dispatcher falls back to the mode-agnostic value above so an
	// operator who only overrides one mode does not have to re-declare
	// the others. The three modes are `qa` (synthesized events / legacy
	// fallback bucket), `issue_ops` (Backlog), and `pr_ops` (In Review).
	BotQAMaxTurnsPerWindow       int   `env:"SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW"`
	BotQATokenCapInput           int64 `env:"SYMPHONY_BOT_QA_TOKEN_CAP_INPUT"`
	BotQATokenCapOutput          int64 `env:"SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT"`
	BotIssueOpsMaxTurnsPerWindow int   `env:"SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW"`
	BotIssueOpsTokenCapInput     int64 `env:"SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT"`
	BotIssueOpsTokenCapOutput    int64 `env:"SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT"`
	BotPROpsMaxTurnsPerWindow    int   `env:"SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW"`
	BotPROpsTokenCapInput        int64 `env:"SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT"`
	BotPROpsTokenCapOutput       int64 `env:"SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT"`
	// BotMentionAliases is the list of bare aliases (without leading "@")
	// that trigger the bot when they appear alone on the first line of a
	// comment (#29). The matcher always prepends "@" before comparing, so
	// config carries clean strings like ["symphony", "s"] and the rule
	// "@ is mandatory in the actual comment" is enforced in code rather
	// than spread across config entries. Env override accepts CSV:
	// SYMPHONY_BOT_MENTION_ALIASES="symphony,s".
	BotMentionAliases []string `env:"SYMPHONY_BOT_MENTION_ALIASES,default=symphony"`
	// BotAllowedAuthors is the allowlist of GitHub login names whose
	// `@<bot>` mentions are honored (#75). Anyone outside the list is
	// silent-dropped — the bot does not reply, post a warning, or hint
	// that an allowlist exists, so a third party probing the bot via
	// prompt-injection sees only silence. An empty list means
	// "repo-owner only" (fail-secure, resolved at filter time per repo);
	// the legacy "empty = wide open" interpretation is intentionally NOT
	// supported. Comparison is case-insensitive at the call site since
	// GitHub logins are case-insensitive. Env override accepts CSV:
	// SYMPHONY_BOT_ALLOWED_AUTHORS="alice,bob".
	BotAllowedAuthors []string `env:"SYMPHONY_BOT_ALLOWED_AUTHORS"`
	// BotModels maps a mention model alias (the suffix after ":" in
	// `@<alias>:<model-alias>`, e.g. "opus" / "sonnet") to the full Claude
	// model ID passed to `claude -p --model`. The keys of this map define
	// the set of valid suffixes — a mention with an unknown suffix is
	// rejected upstream (ParseMention returns matched=false) so the user
	// sees the bot silently fail to react and notices the typo, rather
	// than silently being billed for the default model. Loaded from the
	// `[bot.models]` TOML table and merged on top of built-in defaults
	// ("opus" → claude-opus-4-7, "sonnet" → claude-sonnet-4-6) so adding a
	// third alias does not force the operator to re-list the originals.
	BotModels map[string]string
	// ModelQA is the default Claude model for the QA pool phase (Discussion
	// flow). Override via SYMPHONY_MODEL_QA or [bot] model_qa in config.toml.
	// Default is claude-opus-4-7 (#364 Decision Log #1).
	ModelQA string `env:"SYMPHONY_MODEL_QA,default=claude-opus-4-7"`
	// ModelReview is the default Claude model for the Review pool phase (In
	// Review flow). Override via SYMPHONY_MODEL_REVIEW or [bot] model_review in
	// config.toml. Default is claude-opus-4-7 (#364 Decision Log #2).
	ModelReview string `env:"SYMPHONY_MODEL_REVIEW,default=claude-opus-4-7"`
	// ModelImpl is the default Claude model for the Impl autonomous spawn
	// (Ready → In progress). Override via SYMPHONY_MODEL_IMPL or [bot]
	// model_impl in config.toml. Default is claude-sonnet-4-6 (#364 Decision
	// Log #1).
	ModelImpl string `env:"SYMPHONY_MODEL_IMPL,default=claude-sonnet-4-6"`
	// BotName is the GitHub App's bot login (e.g. "symphony-bot-rengotaku")
	// without the "[bot]" suffix. Used as the bot's identity in the system
	// prompt so the model addresses itself by the right name. Required when
	// BotEnabled=true (validated at daemon startup).
	BotName string `env:"SYMPHONY_BOT_NAME"`
	// BotTimeout is the per-turn wall-clock budget for the Q&A path. When
	// zero (the default), internal/bot falls back to DefaultBotTimeout (5m).
	// Set via SYMPHONY_BOT_TIMEOUT env or [bot] timeout in config.toml.
	BotTimeout time.Duration `env:"SYMPHONY_BOT_TIMEOUT"`
	// GHBotToken is the Fine-grained PAT for the bot account (symphony-bot-rengotaku)
	// used to post the "Symphony 起動" start comment so it appears authored by the
	// bot rather than the repository owner (#471). When empty, the start comment
	// falls back to GHClassicToken (existing behaviour). Other comment paths
	// (failure, success, etc.) are unaffected and continue to use GHClassicToken.
	//
	// Recommended PAT scope: Issues (read & write) on the target repository.
	// Set via GH_BOT_TOKEN env or [bot] bot_token in config.toml.
	GHBotToken string `env:"GH_BOT_TOKEN"`
	// SandboxBotPAT is the Fine-grained PAT used as the sandbox `GH_TOKEN`
	// (#264). When set, it overrides the GitHub App installation token for
	// the sandbox's `GH_TOKEN` env in both coding and bot flows so long
	// claude runs (PR Ops with heavy commit/push loops) cannot race the
	// installation token's ~1h TTL. The daemon-side worktree clone / fetch
	// still uses the installation token via `http.extraHeader` (#102)
	// because that codepath is short-lived and benefits from the App's
	// least-privilege scope. Empty falls back to the legacy #76 behavior
	// (installation token for the sandbox too).
	//
	// Recommended scope: All repositories owned by the operator,
	// permissions=Contents/Issues/Pull-requests/Actions R&W. Discussions
	// intentionally excluded.
	SandboxBotPAT string `env:"SYMPHONY_SANDBOX_BOT_PAT"`
	// WorkspaceDir is the on-disk root under which the worktree subsystem
	// (#98 Phase 1) places `<repo>/main` and per-issue worktrees. Defaults
	// to `<home>/Workspace`; override via `SYMPHONY_WORKSPACE_DIR` or the
	// top-level `workspace.dir` key in `~/.config/symphony/config.toml`.
	// Empty means "fall back to $HOME/Workspace at runtime".
	WorkspaceDir string `env:"SYMPHONY_WORKSPACE_DIR"`
	// PersistLogGzipAfterDays is the age (in days, by file-name date) at
	// which a persistlog jsonl file (#373 / parent #366) is gzip-compressed
	// by the housekeeping goroutine. Files newer than this stay uncompressed
	// so `tail -f` / `jq` work without `zcat`. Default 7 — current day plus
	// the previous week stay hot; older files are gzip'd on the next
	// housekeeping tick. Must be < PersistLogRetentionDays.
	PersistLogGzipAfterDays int `env:"SYMPHONY_LOG_GZIP_AFTER_DAYS,default=7"`
	// PersistLogRetentionDays is the age (in days, by file-name date) at
	// which a persistlog file is deleted by housekeeping (#373 / parent
	// #366). Default 90 — three months of structured event history is
	// enough for incident retros without unbounded disk growth. Set to 0
	// to disable deletion entirely (files are still gzip'd after
	// PersistLogGzipAfterDays).
	PersistLogRetentionDays int `env:"SYMPHONY_LOG_RETENTION_DAYS,default=90"`
	// MetricsAddr is the bind address (host:port) for the daemon-local
	// Prometheus scrape endpoint (#223). The daemon owns this listener
	// because the pool's MetricsRecorder registers against the
	// in-process DefaultRegisterer — the `symphony web` process runs
	// separately and would expose an empty `/metrics`. Empty disables
	// the listener entirely (the recorder still ticks counters in
	// memory; just no scrape endpoint is opened). Default
	// 127.0.0.1:7118 is loopback-only to mirror #6's localhost-only
	// posture for the web UI.
	MetricsAddr string `env:"SYMPHONY_METRICS_ADDR,default=127.0.0.1:7118"`
	// MaxConcurrentRuns caps the number of simultaneously in-progress symphony
	// implementation runs (Ready → In progress). Default 3. Set 1 for legacy
	// single-run behaviour. Override via SYMPHONY_MAX_CONCURRENT_RUNS or
	// [symphony] max_concurrent_runs in config.toml.
	MaxConcurrentRuns int `env:"SYMPHONY_MAX_CONCURRENT_RUNS,default=3"`
	Runner            RunnerConfig
	Sandbox           SandboxConfig
	GithubApp         GithubAppConfig
}

// GithubAppConfig holds GitHub App authentication settings used by the bot
// feature. All fields are optional at load time; consumers (e.g. internal/bot)
// validate completeness before activating the bot.
//
// Override via env vars or the [github_app] section of
// ~/.config/symphony/config.toml.
type GithubAppConfig struct {
	AppID          int64  `env:"SYMPHONY_GITHUB_APP_ID"`
	InstallationID int64  `env:"SYMPHONY_GITHUB_INSTALLATION_ID"`
	PrivateKeyPath string `env:"SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH"`
}

// SandboxConfig holds bubblewrap sandbox settings.
// Override via the [sandbox] section of ~/.config/symphony/config.toml.
type SandboxConfig struct {
	// CacheDirs lists $HOME-relative paths to bind-mount as caches inside the sandbox.
	// Empty means use built-in defaults (go/pkg/mod, .cache/go-build, .npm, .cache/pip).
	CacheDirs []string
	// RoBinds lists $HOME-relative paths to bind-mount read-only inside the sandbox.
	// Symlinks are resolved to their targets automatically.
	RoBinds []string
	// MiseTrustedConfigPaths lists paths (~ expanded) to pass as MISE_TRUSTED_CONFIG_PATHS
	// inside the sandbox. Avoids needing to bind symlinked mise config files into the sandbox.
	MiseTrustedConfigPaths []string
}

// RunnerRetry holds auto-retry policy configuration for the runner.
// Defaults match the spec in #117; override via SYMPHONY_RUNNER_RETRY_*
// env vars or the [runner.retry] section of ~/.config/symphony/config.toml.
type RunnerRetry struct {
	// MaxAttempts is the maximum number of attempts per item (1 = no retry).
	MaxAttempts int `env:"SYMPHONY_RUNNER_RETRY_MAX_ATTEMPTS,default=2"`
	// WindowSecs is the sliding window duration in seconds for MaxPerWindow.
	WindowSecs int `env:"SYMPHONY_RUNNER_RETRY_WINDOW_SECS,default=86400"`
	// MaxPerWindow caps the total number of attempts within WindowSecs.
	MaxPerWindow int `env:"SYMPHONY_RUNNER_RETRY_MAX_PER_WINDOW,default=4"`
}

// RunnerConfig holds heartbeat / timeout thresholds for claude execution.
// Defaults match the legacy hard-coded values; override via SYMPHONY_RUNNER_*
// env vars or the [runner] section of ~/.config/symphony/config.toml.
type RunnerConfig struct {
	ClaudeTimeout              time.Duration `env:"SYMPHONY_RUNNER_CLAUDE_TIMEOUT,default=30m"`
	IdleTimeout                time.Duration `env:"SYMPHONY_RUNNER_IDLE_TIMEOUT,default=5m"`
	ToolIdleTimeout            time.Duration `env:"SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT,default=15m"`
	HeartbeatCheckInterval     time.Duration `env:"SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL,default=30s"`
	RateLimitMaxWait           time.Duration `env:"SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT,default=10m"`
	RateLimitWarningWindow     time.Duration `env:"SYMPHONY_RUNNER_RATE_LIMIT_WARNING_WINDOW,default=5m"`
	RateLimitWarningThreshold  int           `env:"SYMPHONY_RUNNER_RATE_LIMIT_WARNING_THRESHOLD,default=3"`
	RateLimitResetBuffer       time.Duration `env:"SYMPHONY_RUNNER_RATE_LIMIT_RESET_BUFFER,default=10s"`
	CIPushGrace                time.Duration `env:"SYMPHONY_RUNNER_CI_PUSH_GRACE,default=10m"`
	StopMaxAttempts            int           `env:"SYMPHONY_RUNNER_STOP_MAX_ATTEMPTS,default=3"`
	PatternExploreWindow       int           `env:"SYMPHONY_RUNNER_PATTERN_EXPLORE_WINDOW,default=10"`
	PatternExploreMinMatch     int           `env:"SYMPHONY_RUNNER_PATTERN_EXPLORE_MIN_MATCH,default=5"`
	ContextCommentLimit        int           `env:"SYMPHONY_RUNNER_CONTEXT_COMMENT_LIMIT,default=5"`
	ContextCommentBodyMaxChars int           `env:"SYMPHONY_RUNNER_CONTEXT_COMMENT_BODY_MAX_CHARS,default=1000"`
	ContextRelatedBodyMaxChars int           `env:"SYMPHONY_RUNNER_CONTEXT_RELATED_BODY_MAX_CHARS,default=200"`
	// CompactThresholdTokens triggers a `/compact` preflight against the
	// existing Claude session when its last recorded `usage.input_tokens`
	// exceeds this value (#89 decision (3)). Set to 0 to disable. Only fires
	// when a session_id is already bound to the worktree — typically because
	// a bot mention created the session before the flow runner picked up
	// the issue under the unified 1-issue-1-worktree model.
	CompactThresholdTokens int64 `env:"SYMPHONY_RUNNER_COMPACT_THRESHOLD_TOKENS,default=120000"`
	// CompactGrace is the watchdog grace period added when a PreCompact hook
	// event is detected in the events.jsonl. While compact is running the
	// stdout stream goes silent, which would otherwise trigger a heartbeat
	// kill. The grace window is capped at the ClaudeTimeout hard deadline.
	// Override via SYMPHONY_RUNNER_COMPACT_GRACE or [runner].compact_grace.
	CompactGrace time.Duration `env:"SYMPHONY_RUNNER_COMPACT_GRACE,default=5m"`
	// PoolCompactThresholdTokens triggers a `/compact` directive against a
	// long-running pool process (#219) once the cumulative
	// input+cache_read+cache_creation token count for the (issue, phase)
	// pool reaches this value. Distinct from CompactThresholdTokens above
	// (which gates the per-flow `claude -p /compact` preflight, #89): the
	// pool variant operates on the *cumulative* turn-by-turn usage of a
	// single long-running process, while CompactThresholdTokens reads
	// only the most recent transcript line. Default 150_000 — roughly 75%
	// of the 200K-token context window, leaving headroom for the next
	// turn's prompt plus the compact rebuild. Set to 0 to disable.
	PoolCompactThresholdTokens int64 `env:"SYMPHONY_POOL_RESTART_THRESHOLD_TOKENS,default=150000"`

	// PoolIdleTimeoutMin is how long a pool may sit without a turn before
	// the idle sweeper destroys it (#220). The destroy is graceful: pending
	// turns drain, claude SessionEnd hook runs, then the process exits.
	// Default 30 minutes — long enough to absorb a typical Q&A back-and-forth
	// (multiple mentions over a coffee break) but short enough to reclaim
	// idle bwrap+claude memory before it accumulates. Set to 0 to disable
	// idle-based eviction (LRU still applies).
	PoolIdleTimeoutMin int `env:"SYMPHONY_POOL_IDLE_TIMEOUT_MIN,default=30"`

	// PoolMaxSize caps the number of simultaneously alive pools (#220). When
	// a new GetOrWarm would exceed the cap, the LRU pool is destroyed
	// first. Default 8 — comfortably above the steady-state count for a
	// single user (qa + review per active issue, ~3-4 concurrent issues)
	// while bounding total bwrap+claude memory (~500MB × 8 ≈ 4GB).
	// Set to 0 to disable LRU eviction.
	PoolMaxSize int `env:"SYMPHONY_POOL_MAX_SIZE,default=8"`

	// PoolDrainTimeoutSec bounds how long pool destroy waits for the
	// in-flight turn and any queued turns to finish before forcing SIGTERM
	// → SIGKILL (#220). Default 30s. Raise it if the assistant routinely
	// produces long responses; lower it if you'd rather pay a SessionEnd
	// hook miss to keep status-transition latency tight.
	PoolDrainTimeoutSec int `env:"SYMPHONY_POOL_DRAIN_TIMEOUT_SEC,default=30"`

	// PoolShutdownGraceSec is the SIGTERM → SIGKILL grace window passed to
	// Process.Close (#220 + PoC #229 measured ~50ms). Default 10s.
	PoolShutdownGraceSec int `env:"SYMPHONY_POOL_SHUTDOWN_GRACE_SEC,default=10"`

	// PoolCircuitBreakerThreshold is the number of consecutive fallback
	// failures on a single (issue, phase) key that trips the per-key
	// breaker (#235). On trip, the dispatcher skips the fallback path
	// until the recovery timer elapses and posts a single user-visible
	// outage comment. Counts only on-demand fallback *failures* —
	// fallback success or OPEN-state skip do not advance the counter.
	// Default 3.
	PoolCircuitBreakerThreshold int `env:"SYMPHONY_POOL_CB_THRESHOLD,default=3"`

	// PoolCircuitBreakerRecoverySec is how long a tripped breaker stays
	// OPEN before transitioning to HALF_OPEN and admitting one probe
	// call (#235). A successful probe closes the breaker; a failed
	// probe re-opens it and restarts the timer. Default 60s.
	PoolCircuitBreakerRecoverySec int `env:"SYMPHONY_POOL_CB_RECOVERY_SEC,default=60"`

	// PoolEnabled gates the dispatcher's #231 pool path. False (default)
	// keeps every mention on the legacy on-demand RunBot flow; true
	// routes through pool.Manager.DispatchWithFallback so the warm
	// long-running claude handles the turn and the on-demand RunBot
	// path is only reached when the pool process is dead/dying.
	// Override via SYMPHONY_POOL_ENABLED or [runner].pool_enabled.
	PoolEnabled bool `env:"SYMPHONY_POOL_ENABLED,default=false"`

	// PoolMaxProcessAgeMin bounds the wall-clock lifetime of a single
	// pool process. The sweeper retires any pool whose process is older
	// than this even when it is actively touched. Required because the
	// GH App installation token baked into --setenv GH_TOKEN cannot be
	// refreshed in-place (bwrap freezes the env at exec time), so a
	// chatty long-running pool eventually sees its `gh`/`git` token
	// expire. With the GH installation token TTL fixed at 1h and
	// botInstallTokenMinTTL (#73) demanding ≥10m, 50 minutes is the
	// natural safety margin. Set to 0 to disable.
	PoolMaxProcessAgeMin int `env:"SYMPHONY_POOL_MAX_PROCESS_AGE_MIN,default=50"`

	// PoolRestartOnModeSwitch toggles the #222 (b) opt-in: when true,
	// the dispatcher destroys a (issue, phase) pool before the next turn
	// if the incoming mention's quota mode differs from the last one
	// served on that pool (e.g. Q&A → Issue Ops inside a phase=qa pool).
	// False (default) keeps the pool warm across mode switches and relies
	// solely on the always-on preamble to keep prior reasoning from
	// biasing the new turn. Flip to true after measuring whether the
	// preamble alone gives acceptable quality — restart costs one cold
	// start (~$0.13) per detected switch.
	PoolRestartOnModeSwitch bool `env:"SYMPHONY_POOL_RESTART_ON_MODE_SWITCH,default=false"`

	// BotCommandBoardIssueNumbers はコマンドボード issue 番号一覧（後方互換）。
	// カンマ区切りで複数指定可。該当 issue からのメンションには「直接PR禁止」
	// フッターを自動付与する。新規運用では BotCommandBoardLabel によるラベル
	// 判定を推奨。
	// Env: SYMPHONY_BOT_COMMAND_BOARD_ISSUE_NUMBERS="326,327"
	BotCommandBoardIssueNumbers []int `env:"SYMPHONY_BOT_COMMAND_BOARD_ISSUE_NUMBERS"`

	// BotCommandBoardLabel はコマンドボード判定に使う GitHub ラベル名。
	// 該当ラベルが付与された issue/PR からのメンションは BotCommandBoardIssueNumbers
	// と同等の扱い（no-direct-PR フッター + fallback path での編集ツール無効化）
	// となる。issue 番号のハードコードと違い、新規 issue を立てるたびに env や
	// daemon 再起動を要しない。空文字に設定するとラベル判定を無効化する。
	// Env: SYMPHONY_BOT_COMMAND_BOARD_LABEL="claude-command-board"
	BotCommandBoardLabel string `env:"SYMPHONY_BOT_COMMAND_BOARD_LABEL,default=claude-command-board"`

	Retry RunnerRetry
}

// tomlFile represents the optional ~/.config/symphony/config.toml structure.
type tomlFile struct {
	Poller struct {
		Interval string `toml:"interval"`
	} `toml:"poller"`
	Runner struct {
		ClaudeTimeout                 string `toml:"claude_timeout"`
		IdleTimeout                   string `toml:"idle_timeout"`
		ToolIdleTimeout               string `toml:"tool_idle_timeout"`
		HeartbeatCheckInterval        string `toml:"heartbeat_check_interval"`
		RateLimitMaxWait              string `toml:"rate_limit_max_wait"`
		RateLimitWarningWindow        string `toml:"rate_limit_warning_window"`
		RateLimitWarningThreshold     int    `toml:"rate_limit_warning_threshold"`
		RateLimitResetBuffer          string `toml:"rate_limit_reset_buffer"`
		CIPushGrace                   string `toml:"ci_push_grace"`
		StopMaxAttempts               int    `toml:"stop_max_attempts"`
		PatternExploreWindow          int    `toml:"pattern_explore_window"`
		PatternExploreMinMatch        int    `toml:"pattern_explore_min_match"`
		ContextCommentLimit           int    `toml:"context_comment_limit"`
		ContextCommentBodyMaxChars    int    `toml:"context_comment_body_max_chars"`
		ContextRelatedBodyMaxChars    int    `toml:"context_related_body_max_chars"`
		CompactThresholdTokens        int64  `toml:"compact_threshold_tokens"`
		CompactGrace                  string `toml:"compact_grace"`
		PoolCompactThresholdTokens    int64  `toml:"pool_compact_threshold_tokens"`
		PoolIdleTimeoutMin            int    `toml:"pool_idle_timeout_min"`
		PoolMaxSize                   int    `toml:"pool_max_size"`
		PoolDrainTimeoutSec           int    `toml:"pool_drain_timeout_sec"`
		PoolShutdownGraceSec          int    `toml:"pool_shutdown_grace_sec"`
		PoolCircuitBreakerThreshold   int    `toml:"pool_circuit_breaker_threshold"`
		PoolCircuitBreakerRecoverySec int    `toml:"pool_circuit_breaker_recovery_sec"`
		PoolEnabled                   *bool  `toml:"pool_enabled"`
		PoolMaxProcessAgeMin          int    `toml:"pool_max_process_age_min"`
		Retry                         struct {
			MaxAttempts  int `toml:"max_attempts"`
			WindowSecs   int `toml:"window_secs"`
			MaxPerWindow int `toml:"max_per_window"`
		} `toml:"retry"`
	} `toml:"runner"`
	Sandbox struct {
		CacheDirs              []string `toml:"cache_dirs"`
		RoBinds                []string `toml:"ro_binds"`
		MiseTrustedConfigPaths []string `toml:"mise_trusted_config_paths"`
	} `toml:"sandbox"`
	GithubApp struct {
		AppID          int64  `toml:"app_id"`
		InstallationID int64  `toml:"installation_id"`
		PrivateKeyPath string `toml:"private_key_path"`
	} `toml:"github_app"`
	Bot struct {
		Enabled           *bool  `toml:"enabled"`
		Interval          string `toml:"interval"`
		ReactionInterval  string `toml:"reaction_interval"`
		FetchInterval     string `toml:"fetch_interval"`
		Cooldown          string `toml:"cooldown"`
		MaxTurnsPerWindow int    `toml:"max_turns_per_window"`
		TurnWindow        string `toml:"turn_window"`
		TokenCapInput     int64  `toml:"token_cap_input"`
		TokenCapOutput    int64  `toml:"token_cap_output"`
		// Per-mode caps (#60). Zero / negative means "use the mode-agnostic
		// value above"; positive values override on that mode only.
		QAMaxTurnsPerWindow       int               `toml:"qa_max_turns_per_window"`
		QATokenCapInput           int64             `toml:"qa_token_cap_input"`
		QATokenCapOutput          int64             `toml:"qa_token_cap_output"`
		IssueOpsMaxTurnsPerWindow int               `toml:"issue_ops_max_turns_per_window"`
		IssueOpsTokenCapInput     int64             `toml:"issue_ops_token_cap_input"`
		IssueOpsTokenCapOutput    int64             `toml:"issue_ops_token_cap_output"`
		PROpsMaxTurnsPerWindow    int               `toml:"pr_ops_max_turns_per_window"`
		PROpsTokenCapInput        int64             `toml:"pr_ops_token_cap_input"`
		PROpsTokenCapOutput       int64             `toml:"pr_ops_token_cap_output"`
		MaxConcurrentRuns         int               `toml:"max_concurrent_runs"`
		MentionAliases            []string          `toml:"mention_aliases"`
		AllowedAuthors            []string          `toml:"allowed_authors"`
		Models                    map[string]string `toml:"models"`
		ModelQA                   string            `toml:"model_qa"`
		ModelReview               string            `toml:"model_review"`
		ModelImpl                 string            `toml:"model_impl"`
		Name                      string            `toml:"bot_name"`
		Timeout                   string            `toml:"timeout"`
		SandboxPAT                string            `toml:"sandbox_pat"`
		BotToken                  string            `toml:"bot_token"`
	} `toml:"bot"`
	Web struct {
		Addr            string `toml:"addr"`
		ShutdownTimeout string `toml:"shutdown_timeout"`
		ReadTimeout     string `toml:"read_timeout"`
		WriteTimeout    string `toml:"write_timeout"`
		IdleTimeout     string `toml:"idle_timeout"`
	} `toml:"web"`
	Workspace struct {
		Dir string `toml:"dir"`
	} `toml:"workspace"`
	Metrics struct {
		Addr string `toml:"addr"`
	} `toml:"metrics"`
	Symphony struct {
		MaxConcurrentRuns int `toml:"max_concurrent_runs"`
	} `toml:"symphony"`
}

// DefaultBotModels returns the built-in alias → full Claude model ID map
// for bot mention model selection. Used as the base layer that any TOML
// `[bot.models]` overrides merge into per-key, so an operator who only
// wants to bump the opus pin does not have to re-list sonnet.
//
// Keep this in sync with the bot mention docs in docs/bot.md.
func DefaultBotModels() map[string]string {
	return map[string]string{
		"opus":   "claude-opus-4-7",
		"sonnet": "claude-sonnet-4-6",
	}
}

// BotModelAliases returns the sorted set of model-alias suffixes the bot
// recognizes after the ":" in a mention (e.g. []string{"opus", "sonnet"}).
// The bot parser uses this to decide whether `@<alias>:<suffix>` is a
// valid mention or should be silently dropped (unknown suffix → not a
// trigger, per #55: typo'd suffix MUST NOT fall back to the default model).
func (c *Config) BotModelAliases() []string {
	if len(c.BotModels) == 0 {
		return nil
	}
	keys := make([]string, 0, len(c.BotModels))
	for k := range c.BotModels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Load reads configuration, with config.toml providing defaults that env vars
// can override.
func Load(ctx context.Context) (*Config, error) {
	var cfg Config
	if err := envconfig.Process(ctx, &cfg); err != nil {
		return nil, err
	}

	cfg.BotModels = DefaultBotModels()

	tf, ok := loadTomlFile()
	if !ok {
		return &cfg, nil
	}

	if os.Getenv("SYMPHONY_POLL_INTERVAL") == "" && tf.Poller.Interval != "" {
		if d, err := time.ParseDuration(tf.Poller.Interval); err == nil && d > 0 {
			cfg.PollInterval = d
		}
	}

	applyTomlDuration("SYMPHONY_RUNNER_CLAUDE_TIMEOUT", tf.Runner.ClaudeTimeout, &cfg.Runner.ClaudeTimeout)
	applyTomlDuration("SYMPHONY_RUNNER_IDLE_TIMEOUT", tf.Runner.IdleTimeout, &cfg.Runner.IdleTimeout)
	applyTomlDuration("SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT", tf.Runner.ToolIdleTimeout, &cfg.Runner.ToolIdleTimeout)
	applyTomlDuration("SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL", tf.Runner.HeartbeatCheckInterval, &cfg.Runner.HeartbeatCheckInterval)
	applyTomlDuration("SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT", tf.Runner.RateLimitMaxWait, &cfg.Runner.RateLimitMaxWait)
	applyTomlDuration("SYMPHONY_RUNNER_RATE_LIMIT_WARNING_WINDOW", tf.Runner.RateLimitWarningWindow, &cfg.Runner.RateLimitWarningWindow)
	applyTomlInt("SYMPHONY_RUNNER_RATE_LIMIT_WARNING_THRESHOLD", tf.Runner.RateLimitWarningThreshold, &cfg.Runner.RateLimitWarningThreshold)
	applyTomlDuration("SYMPHONY_RUNNER_RATE_LIMIT_RESET_BUFFER", tf.Runner.RateLimitResetBuffer, &cfg.Runner.RateLimitResetBuffer)
	applyTomlDuration("SYMPHONY_RUNNER_CI_PUSH_GRACE", tf.Runner.CIPushGrace, &cfg.Runner.CIPushGrace)
	applyTomlInt("SYMPHONY_RUNNER_STOP_MAX_ATTEMPTS", tf.Runner.StopMaxAttempts, &cfg.Runner.StopMaxAttempts)
	applyTomlInt("SYMPHONY_RUNNER_PATTERN_EXPLORE_WINDOW", tf.Runner.PatternExploreWindow, &cfg.Runner.PatternExploreWindow)
	applyTomlInt("SYMPHONY_RUNNER_PATTERN_EXPLORE_MIN_MATCH", tf.Runner.PatternExploreMinMatch, &cfg.Runner.PatternExploreMinMatch)
	applyTomlInt("SYMPHONY_RUNNER_CONTEXT_COMMENT_LIMIT", tf.Runner.ContextCommentLimit, &cfg.Runner.ContextCommentLimit)
	applyTomlInt("SYMPHONY_RUNNER_CONTEXT_COMMENT_BODY_MAX_CHARS", tf.Runner.ContextCommentBodyMaxChars, &cfg.Runner.ContextCommentBodyMaxChars)
	applyTomlInt("SYMPHONY_RUNNER_CONTEXT_RELATED_BODY_MAX_CHARS", tf.Runner.ContextRelatedBodyMaxChars, &cfg.Runner.ContextRelatedBodyMaxChars)
	applyTomlInt64("SYMPHONY_RUNNER_COMPACT_THRESHOLD_TOKENS", tf.Runner.CompactThresholdTokens, &cfg.Runner.CompactThresholdTokens)
	applyTomlDuration("SYMPHONY_RUNNER_COMPACT_GRACE", tf.Runner.CompactGrace, &cfg.Runner.CompactGrace)
	applyTomlInt64("SYMPHONY_POOL_RESTART_THRESHOLD_TOKENS", tf.Runner.PoolCompactThresholdTokens, &cfg.Runner.PoolCompactThresholdTokens)
	applyTomlInt("SYMPHONY_POOL_IDLE_TIMEOUT_MIN", tf.Runner.PoolIdleTimeoutMin, &cfg.Runner.PoolIdleTimeoutMin)
	applyTomlInt("SYMPHONY_POOL_MAX_SIZE", tf.Runner.PoolMaxSize, &cfg.Runner.PoolMaxSize)
	applyTomlInt("SYMPHONY_POOL_DRAIN_TIMEOUT_SEC", tf.Runner.PoolDrainTimeoutSec, &cfg.Runner.PoolDrainTimeoutSec)
	applyTomlInt("SYMPHONY_POOL_SHUTDOWN_GRACE_SEC", tf.Runner.PoolShutdownGraceSec, &cfg.Runner.PoolShutdownGraceSec)
	applyTomlInt("SYMPHONY_POOL_CB_THRESHOLD", tf.Runner.PoolCircuitBreakerThreshold, &cfg.Runner.PoolCircuitBreakerThreshold)
	applyTomlInt("SYMPHONY_POOL_CB_RECOVERY_SEC", tf.Runner.PoolCircuitBreakerRecoverySec, &cfg.Runner.PoolCircuitBreakerRecoverySec)
	applyTomlInt("SYMPHONY_POOL_MAX_PROCESS_AGE_MIN", tf.Runner.PoolMaxProcessAgeMin, &cfg.Runner.PoolMaxProcessAgeMin)
	if os.Getenv("SYMPHONY_POOL_ENABLED") == "" && tf.Runner.PoolEnabled != nil {
		cfg.Runner.PoolEnabled = *tf.Runner.PoolEnabled
	}
	applyTomlInt("SYMPHONY_RUNNER_RETRY_MAX_ATTEMPTS", tf.Runner.Retry.MaxAttempts, &cfg.Runner.Retry.MaxAttempts)
	applyTomlInt("SYMPHONY_RUNNER_RETRY_WINDOW_SECS", tf.Runner.Retry.WindowSecs, &cfg.Runner.Retry.WindowSecs)
	applyTomlInt("SYMPHONY_RUNNER_RETRY_MAX_PER_WINDOW", tf.Runner.Retry.MaxPerWindow, &cfg.Runner.Retry.MaxPerWindow)

	if len(tf.Sandbox.CacheDirs) > 0 {
		cfg.Sandbox.CacheDirs = tf.Sandbox.CacheDirs
	}
	if len(tf.Sandbox.RoBinds) > 0 {
		cfg.Sandbox.RoBinds = tf.Sandbox.RoBinds
	}
	if len(tf.Sandbox.MiseTrustedConfigPaths) > 0 {
		cfg.Sandbox.MiseTrustedConfigPaths = tf.Sandbox.MiseTrustedConfigPaths
	}

	applyTomlInt64("SYMPHONY_GITHUB_APP_ID", tf.GithubApp.AppID, &cfg.GithubApp.AppID)
	applyTomlInt64("SYMPHONY_GITHUB_INSTALLATION_ID", tf.GithubApp.InstallationID, &cfg.GithubApp.InstallationID)
	applyTomlString("SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH", tf.GithubApp.PrivateKeyPath, &cfg.GithubApp.PrivateKeyPath)

	if os.Getenv("SYMPHONY_BOT_ENABLED") == "" && tf.Bot.Enabled != nil {
		cfg.BotEnabled = *tf.Bot.Enabled
	}
	applyTomlDuration("SYMPHONY_BOT_POLL_INTERVAL", tf.Bot.Interval, &cfg.BotPollInterval)
	applyTomlDuration("SYMPHONY_BOT_REACTION_INTERVAL", tf.Bot.ReactionInterval, &cfg.BotReactionInterval)
	applyTomlDuration("SYMPHONY_BOT_FETCH_INTERVAL", tf.Bot.FetchInterval, &cfg.BotFetchInterval)
	applyTomlDuration("SYMPHONY_BOT_COOLDOWN", tf.Bot.Cooldown, &cfg.BotCooldown)
	applyTomlInt("SYMPHONY_BOT_MAX_TURNS_PER_WINDOW", tf.Bot.MaxTurnsPerWindow, &cfg.BotMaxTurnsPerWindow)
	applyTomlDuration("SYMPHONY_BOT_TURN_WINDOW", tf.Bot.TurnWindow, &cfg.BotTurnWindow)
	applyTomlInt64("SYMPHONY_BOT_TOKEN_CAP_INPUT", tf.Bot.TokenCapInput, &cfg.BotTokenCapInput)
	applyTomlInt64("SYMPHONY_BOT_TOKEN_CAP_OUTPUT", tf.Bot.TokenCapOutput, &cfg.BotTokenCapOutput)
	applyTomlInt("SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW", tf.Bot.QAMaxTurnsPerWindow, &cfg.BotQAMaxTurnsPerWindow)
	applyTomlInt64("SYMPHONY_BOT_QA_TOKEN_CAP_INPUT", tf.Bot.QATokenCapInput, &cfg.BotQATokenCapInput)
	applyTomlInt64("SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT", tf.Bot.QATokenCapOutput, &cfg.BotQATokenCapOutput)
	applyTomlInt("SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW", tf.Bot.IssueOpsMaxTurnsPerWindow, &cfg.BotIssueOpsMaxTurnsPerWindow)
	applyTomlInt64("SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT", tf.Bot.IssueOpsTokenCapInput, &cfg.BotIssueOpsTokenCapInput)
	applyTomlInt64("SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT", tf.Bot.IssueOpsTokenCapOutput, &cfg.BotIssueOpsTokenCapOutput)
	applyTomlInt("SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW", tf.Bot.PROpsMaxTurnsPerWindow, &cfg.BotPROpsMaxTurnsPerWindow)
	applyTomlInt64("SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT", tf.Bot.PROpsTokenCapInput, &cfg.BotPROpsTokenCapInput)
	applyTomlInt64("SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT", tf.Bot.PROpsTokenCapOutput, &cfg.BotPROpsTokenCapOutput)
	applyTomlInt("SYMPHONY_BOT_MAX_CONCURRENT_RUNS", tf.Bot.MaxConcurrentRuns, &cfg.BotMaxConcurrentRuns)
	applyTomlStringSlice("SYMPHONY_BOT_MENTION_ALIASES", tf.Bot.MentionAliases, &cfg.BotMentionAliases)
	applyTomlStringSlice("SYMPHONY_BOT_ALLOWED_AUTHORS", tf.Bot.AllowedAuthors, &cfg.BotAllowedAuthors)
	// Merge TOML overrides on top of the built-in defaults per-key so an
	// operator who only wants to bump one alias does not have to re-list
	// the others. Empty value drops the key (lets operators remove an
	// alias if they really want to — `opus = ""` in TOML).
	for k, v := range tf.Bot.Models {
		if v == "" {
			delete(cfg.BotModels, k)
			continue
		}
		cfg.BotModels[k] = v
	}
	applyTomlString("SYMPHONY_MODEL_QA", tf.Bot.ModelQA, &cfg.ModelQA)
	applyTomlString("SYMPHONY_MODEL_REVIEW", tf.Bot.ModelReview, &cfg.ModelReview)
	applyTomlString("SYMPHONY_MODEL_IMPL", tf.Bot.ModelImpl, &cfg.ModelImpl)
	applyTomlString("SYMPHONY_BOT_NAME", tf.Bot.Name, &cfg.BotName)
	applyTomlDuration("SYMPHONY_BOT_TIMEOUT", tf.Bot.Timeout, &cfg.BotTimeout)
	applyTomlString("SYMPHONY_SANDBOX_BOT_PAT", tf.Bot.SandboxPAT, &cfg.SandboxBotPAT)
	applyTomlString("GH_BOT_TOKEN", tf.Bot.BotToken, &cfg.GHBotToken)
	applyTomlString("SYMPHONY_WORKSPACE_DIR", tf.Workspace.Dir, &cfg.WorkspaceDir)
	applyTomlString("SYMPHONY_METRICS_ADDR", tf.Metrics.Addr, &cfg.MetricsAddr)
	applyTomlInt("SYMPHONY_MAX_CONCURRENT_RUNS", tf.Symphony.MaxConcurrentRuns, &cfg.MaxConcurrentRuns)

	return &cfg, nil
}

// StartCommentToken returns the GitHub token used to post the "Symphony 起動"
// start comment (#471). When GHBotToken is set, the comment is posted by the
// bot account (symphony-bot-rengotaku); otherwise it falls back to
// GHClassicToken so deployments without a bot PAT continue to work.
func (c *Config) StartCommentToken() string {
	if c.GHBotToken != "" {
		return c.GHBotToken
	}
	return c.GHClassicToken
}

// ResolveWorkspaceDir returns the configured WorkspaceDir or, when unset,
// `<home>/Workspace`. Used by the runner and bot to anchor the
// internal/worktree subsystem so test paths and production paths agree on
// a single fallback rule.
func (c *Config) ResolveWorkspaceDir(home string) string {
	if c.WorkspaceDir != "" {
		return c.WorkspaceDir
	}
	return filepath.Join(home, "Workspace")
}

// LoadWorkspaceDir resolves the workspace dir without requiring the rest
// of Config (most importantly GH_CLASSIC_TOKEN) to be set — the standalone
// CLI subcommands `symphony clone` / `symphony tree …` (#99 Phase 2) only
// need the workspace root, not the full daemon config, so forcing the
// classic PAT just to clone would be a needless papercut for first-time
// users.
//
// Resolution order matches the full Load path:
//
//  1. SYMPHONY_WORKSPACE_DIR env
//  2. [workspace] dir in ~/.config/symphony/config.toml
//  3. <home>/Workspace
func LoadWorkspaceDir(home string) string {
	if w := os.Getenv("SYMPHONY_WORKSPACE_DIR"); w != "" {
		return w
	}
	if tf, ok := loadTomlFile(); ok && tf.Workspace.Dir != "" {
		return tf.Workspace.Dir
	}
	return filepath.Join(home, "Workspace")
}

// applyTomlDuration writes the toml-sourced duration to target only when the
// corresponding env var is unset and the toml value parses as a positive
// duration. Invalid or non-positive values are silently ignored so the env-
// derived default remains in place.
func applyTomlDuration(envName, tomlValue string, target *time.Duration) {
	if os.Getenv(envName) != "" || tomlValue == "" {
		return
	}
	d, err := time.ParseDuration(tomlValue)
	if err != nil || d <= 0 {
		return
	}
	*target = d
}

// applyTomlInt writes the toml-sourced int to target only when the corresponding
// env var is unset and the toml value is positive. Zero/negative values are
// silently ignored so the env-derived default remains in place.
func applyTomlInt(envName string, tomlValue int, target *int) {
	if os.Getenv(envName) != "" || tomlValue <= 0 {
		return
	}
	*target = tomlValue
}

// applyTomlInt64 writes the toml-sourced int64 to target only when the
// corresponding env var is unset and the toml value is positive. Zero/negative
// values are silently ignored.
func applyTomlInt64(envName string, tomlValue int64, target *int64) {
	if os.Getenv(envName) != "" || tomlValue <= 0 {
		return
	}
	*target = tomlValue
}

// applyTomlString writes the toml-sourced string to target only when the
// corresponding env var is unset and the toml value is non-empty.
func applyTomlString(envName, tomlValue string, target *string) {
	if os.Getenv(envName) != "" || tomlValue == "" {
		return
	}
	*target = tomlValue
}

// applyTomlStringSlice writes the toml-sourced slice to target only when the
// corresponding env var is unset and the toml value is non-empty.
func applyTomlStringSlice(envName string, tomlValue []string, target *[]string) {
	if os.Getenv(envName) != "" || len(tomlValue) == 0 {
		return
	}
	*target = tomlValue
}

func loadTomlFile() (*tomlFile, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false
	}
	path := filepath.Join(home, ".config", "symphony", "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var f tomlFile
	if err := toml.Unmarshal(data, &f); err != nil {
		return nil, false
	}
	return &f, true
}
