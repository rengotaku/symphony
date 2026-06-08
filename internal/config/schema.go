package config

import "time"

// FieldType enumerates the value types a config field can hold.
type FieldType string

const (
	FieldTypeString      FieldType = "string"
	FieldTypeDuration    FieldType = "duration"
	FieldTypeInt         FieldType = "int"
	FieldTypeInt64       FieldType = "int64"
	FieldTypeBool        FieldType = "bool"
	FieldTypeStringSlice FieldType = "[]string"
	FieldTypeIntSlice    FieldType = "[]int"
	FieldTypeStringMap   FieldType = "map[string]string"
)

// FieldMeta holds the metadata for a single configuration key.
type FieldMeta struct {
	// Type is the Go value type for this field.
	Type FieldType
	// Default is the value applied when neither env nor TOML supplies one.
	// nil means "no default" (field stays absent / zero value).
	Default any
	// Required means Load returns an error when the field is absent after
	// env+TOML loading.
	Required bool
	// EnvVar is the environment variable that overrides the TOML / default.
	// Empty means this field has no env override.
	EnvVar string
	// Description is a human-readable summary shown in GET /api/config/schema.
	Description string
}

// Schema maps every canonical dotted-key to its metadata.
// Keys use the TOML dotted-path convention (e.g. "runner.claude_timeout").
// Fields that have no TOML section use a normalised flat name derived from
// the env-var (strip SYMPHONY_/APP_/LOG_/GH_ prefix, lowercase).
//
// All default values live here — the loader never hard-codes them.
// Adding a new TOML key + a matching entry here is the only change needed
// for it to appear in GET /api/config/schema.
var Schema = map[string]FieldMeta{
	// ─── top-level env-only ──────────────────────────────────────────────────
	"app_env": {
		Type:        FieldTypeString,
		Default:     "development",
		EnvVar:      "APP_ENV",
		Description: "Application environment (development / production).",
	},
	"log_level": {
		Type:        FieldTypeString,
		Default:     "info",
		EnvVar:      "LOG_LEVEL",
		Description: "Minimum log level (debug / info / warn / error).",
	},
	"gh_classic_token": {
		Type:        FieldTypeString,
		Required:    true,
		EnvVar:      "GH_CLASSIC_TOKEN",
		Description: "GitHub Classic PAT used for Projects v2 GraphQL and REST calls.",
	},
	"project_id": {
		Type:        FieldTypeString,
		Default:     "PVT_kwHOADGAFs4BWfYu",
		EnvVar:      "SYMPHONY_PROJECT_ID",
		Description: "GitHub Projects v2 project node ID.",
	},
	"status_field_id": {
		Type:        FieldTypeString,
		Default:     "PVTSSF_lAHOADGAFs4BWfYuzhRzN14",
		EnvVar:      "SYMPHONY_STATUS_FIELD_ID",
		Description: "GitHub Projects v2 Status field node ID.",
	},
	"status_discussion_id": {
		Type:        FieldTypeString,
		Default:     "4cc7ec45",
		EnvVar:      "SYMPHONY_STATUS_DISCUSSION_ID",
		Description: "Project v2 Status option ID for Discussion.",
	},
	"status_tasks_id": {
		Type:        FieldTypeString,
		Default:     "ecacfb03",
		EnvVar:      "SYMPHONY_STATUS_TASKS_ID",
		Description: "Project v2 Status option ID for Tasks.",
	},
	"status_ready_id": {
		Type:        FieldTypeString,
		Default:     "61e5a76f",
		EnvVar:      "SYMPHONY_STATUS_READY_ID",
		Description: "Project v2 Status option ID for Ready.",
	},
	"status_backlog_id": {
		Type:        FieldTypeString,
		Default:     "132beccd",
		EnvVar:      "SYMPHONY_STATUS_BACKLOG_ID",
		Description: "Project v2 Status option ID for Backlog.",
	},
	"status_in_progress_id": {
		Type:        FieldTypeString,
		Default:     "9df55632",
		EnvVar:      "SYMPHONY_STATUS_IN_PROGRESS_ID",
		Description: "Project v2 Status option ID for In progress.",
	},
	"status_in_review_id": {
		Type:        FieldTypeString,
		Default:     "5f7caced",
		EnvVar:      "SYMPHONY_STATUS_IN_REVIEW_ID",
		Description: "Project v2 Status option ID for In review.",
	},
	"status_done_id": {
		Type:        FieldTypeString,
		Default:     "efec2bce",
		EnvVar:      "SYMPHONY_STATUS_DONE_ID",
		Description: "Project v2 Status option ID for Done.",
	},
	"status_failed_id": {
		Type:        FieldTypeString,
		Default:     "4d0d86c3",
		EnvVar:      "SYMPHONY_STATUS_FAILED_ID",
		Description: "Project v2 Status option ID for Failed.",
	},
	"status_command_board_id": {
		Type:        FieldTypeString,
		Default:     "e205d492",
		EnvVar:      "SYMPHONY_STATUS_COMMAND_BOARD_ID",
		Description: "Project v2 Status option ID for Commands (command-board bucket).",
	},
	"log.gzip_after_days": {
		Type:        FieldTypeInt,
		Default:     7,
		EnvVar:      "SYMPHONY_LOG_GZIP_AFTER_DAYS",
		Description: "Age in days at which a persistlog file is gzip-compressed.",
	},
	"log.retention_days": {
		Type:        FieldTypeInt,
		Default:     90,
		EnvVar:      "SYMPHONY_LOG_RETENTION_DAYS",
		Description: "Age in days at which a persistlog file is deleted.",
	},

	// ─── poller section ──────────────────────────────────────────────────────
	"poller.interval": {
		Type:        FieldTypeDuration,
		Default:     30 * time.Second,
		EnvVar:      "SYMPHONY_POLL_INTERVAL",
		Description: "How often the poller queries GitHub Projects v2.",
	},

	// ─── workspace section ───────────────────────────────────────────────────
	"workspace.dir": {
		Type:        FieldTypeString,
		Default:     "",
		EnvVar:      "SYMPHONY_WORKSPACE_DIR",
		Description: "Root directory for worktrees. Defaults to ~/Workspace when empty.",
	},

	// ─── metrics section ─────────────────────────────────────────────────────
	"metrics.addr": {
		Type:        FieldTypeString,
		Default:     "127.0.0.1:7118",
		EnvVar:      "SYMPHONY_METRICS_ADDR",
		Description: "Bind address for the daemon-local Prometheus scrape endpoint.",
	},

	// ─── headroom section (#628) ─────────────────────────────────────────────
	// opt-in context-compression proxy. The daemon starts headroom.bin once as
	// a long-lived shared service (warm-up ~20s precludes per-run startup) and
	// polls /livez until healthy. enabled=false is a strict no-op: nothing is
	// started and existing behavior is unchanged.
	"headroom.enabled": {
		Type:        FieldTypeBool,
		Default:     false,
		EnvVar:      "SYMPHONY_HEADROOM_ENABLED",
		Description: "Opt-in gate for the headroom context-compression proxy. Default false; when false the daemon starts nothing and behaves identically to a build without headroom.",
	},
	"headroom.port": {
		Type:        FieldTypeInt,
		Default:     8787,
		EnvVar:      "SYMPHONY_HEADROOM_PORT",
		Description: "Loopback port the headroom proxy listens on. Used for the /livez health poll and BaseURL(); headroom.bin must be configured to listen on this same port.",
	},
	"headroom.bin": {
		Type:        FieldTypeString,
		Default:     "",
		EnvVar:      "SYMPHONY_HEADROOM_BIN",
		Description: "Launch command for the operator-installed headroom proxy (e.g. \"~/headroom-poc/venv/bin/headroom proxy --port 8787\"). Required when headroom.enabled=true. symphony only starts/monitors it; it never pip-installs headroom.",
	},
	"headroom.mode": {
		Type:        FieldTypeString,
		Default:     "token",
		EnvVar:      "SYMPHONY_HEADROOM_MODE",
		Description: "Compression mode the operator runs headroom in: \"token\" (rewrites past turns for max token savings) or \"cache\" (freezes past turns to preserve prefix-cache hits). Recorded and validated by symphony; reflect the chosen mode in headroom.bin flags.",
	},

	// ─── symphony section ────────────────────────────────────────────────────
	"symphony.max_concurrent_runs": {
		Type:        FieldTypeInt,
		Default:     3,
		EnvVar:      "SYMPHONY_MAX_CONCURRENT_RUNS",
		Description: "Maximum number of simultaneous implementation runs.",
	},

	// ─── github_app section ──────────────────────────────────────────────────
	"github_app.app_id": {
		Type:        FieldTypeInt64,
		Default:     nil,
		EnvVar:      "SYMPHONY_GITHUB_APP_ID",
		Description: "GitHub App numeric ID.",
	},
	"github_app.installation_id": {
		Type:        FieldTypeInt64,
		Default:     nil,
		EnvVar:      "SYMPHONY_GITHUB_INSTALLATION_ID",
		Description: "GitHub App installation ID.",
	},
	"github_app.private_key_path": {
		Type:        FieldTypeString,
		Default:     "",
		EnvVar:      "SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH",
		Description: "Path to the GitHub App private key PEM file.",
	},

	// ─── sandbox section ─────────────────────────────────────────────────────
	"sandbox.cache_dirs": {
		Type:        FieldTypeStringSlice,
		Default:     nil,
		EnvVar:      "",
		Description: "$HOME-relative paths bind-mounted as caches inside the sandbox.",
	},
	"sandbox.ro_binds": {
		Type:        FieldTypeStringSlice,
		Default:     nil,
		EnvVar:      "",
		Description: "$HOME-relative paths bind-mounted read-only inside the sandbox.",
	},
	"sandbox.mise_trusted_config_paths": {
		Type:        FieldTypeStringSlice,
		Default:     nil,
		EnvVar:      "",
		Description: "Paths passed as MISE_TRUSTED_CONFIG_PATHS inside the sandbox.",
	},

	// ─── bot section ─────────────────────────────────────────────────────────
	"bot.interval": {
		Type:        FieldTypeDuration,
		Default:     60 * time.Second,
		EnvVar:      "SYMPHONY_BOT_POLL_INTERVAL",
		Description: "How often the bot poller fetches project items from GitHub.",
	},
	"bot.reaction_interval": {
		Type:        FieldTypeDuration,
		Default:     0 * time.Second,
		EnvVar:      "SYMPHONY_BOT_REACTION_INTERVAL",
		Description: "How often DB-item pollers read from bot_project_items. Zero falls back to bot.interval.",
	},
	"bot.fetch_interval": {
		Type:        FieldTypeDuration,
		Default:     0 * time.Second,
		EnvVar:      "SYMPHONY_BOT_FETCH_INTERVAL",
		Description: "How often fetch_items goroutine hits GitHub GraphQL. Zero falls back to bot.interval.",
	},
	"bot.max_concurrent_runs": {
		Type:        FieldTypeInt,
		Default:     3,
		EnvVar:      "SYMPHONY_BOT_MAX_CONCURRENT_RUNS",
		Description: "Maximum concurrent mention Handle calls per tick.",
	},
	"bot.cooldown": {
		Type:        FieldTypeDuration,
		Default:     60 * time.Second,
		EnvVar:      "SYMPHONY_BOT_COOLDOWN",
		Description: "Minimum gap between two Q&A responses on the same thread.",
	},
	"bot.max_turns_per_window": {
		Type:        FieldTypeInt,
		Default:     20,
		EnvVar:      "SYMPHONY_BOT_MAX_TURNS_PER_WINDOW",
		Description: "Maximum Q&A turns per thread inside the turn window.",
	},
	"bot.turn_window": {
		Type:        FieldTypeDuration,
		Default:     24 * time.Hour,
		EnvVar:      "SYMPHONY_BOT_TURN_WINDOW",
		Description: "Rolling window over which max_turns_per_window applies.",
	},
	"bot.token_cap_input": {
		Type:        FieldTypeInt64,
		Default:     int64(500_000),
		EnvVar:      "SYMPHONY_BOT_TOKEN_CAP_INPUT",
		Description: "Per-thread input token cap (freezes conversation when exhausted).",
	},
	"bot.token_cap_output": {
		Type:        FieldTypeInt64,
		Default:     int64(100_000),
		EnvVar:      "SYMPHONY_BOT_TOKEN_CAP_OUTPUT",
		Description: "Per-thread output token cap.",
	},
	// Per-mode overrides for turn-window and token caps. When unset (0), each key
	// explicitly defers to its mode-agnostic counterpart via ThrottlesByMode
	// (internal/bot/throttle.go) and CostCapsByMode (internal/bot/cost_cap.go).
	// Set to a positive integer to tighten or relax limits for that mode alone.
	"bot.qa_max_turns_per_window": {
		Type:        FieldTypeInt,
		EnvVar:      "SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW",
		Description: "QA mode override for bot.max_turns_per_window (internal/bot/throttle.go:ThrottlesByMode). When unset or 0, defers to bot.max_turns_per_window. Set to a positive integer to apply a different per-window turn limit to QA threads only.",
	},
	"bot.qa_token_cap_input": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_QA_TOKEN_CAP_INPUT",
		Description: "QA mode override for bot.token_cap_input (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_input. Set to a positive integer to apply a different per-thread input token cap to QA threads only.",
	},
	"bot.qa_token_cap_output": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT",
		Description: "QA mode override for bot.token_cap_output (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_output. Set to a positive integer to apply a different per-thread output token cap to QA threads only.",
	},
	"bot.issue_ops_max_turns_per_window": {
		Type:        FieldTypeInt,
		EnvVar:      "SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW",
		Description: "Issue Ops mode override for bot.max_turns_per_window (internal/bot/throttle.go:ThrottlesByMode). When unset or 0, defers to bot.max_turns_per_window. Set to a positive integer to apply a different per-window turn limit to Issue Ops threads only.",
	},
	"bot.issue_ops_token_cap_input": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT",
		Description: "Issue Ops mode override for bot.token_cap_input (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_input. Set to a positive integer to apply a different per-thread input token cap to Issue Ops threads only.",
	},
	"bot.issue_ops_token_cap_output": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT",
		Description: "Issue Ops mode override for bot.token_cap_output (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_output. Set to a positive integer to apply a different per-thread output token cap to Issue Ops threads only.",
	},
	"bot.pr_ops_max_turns_per_window": {
		Type:        FieldTypeInt,
		EnvVar:      "SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW",
		Description: "PR Ops mode override for bot.max_turns_per_window (internal/bot/throttle.go:ThrottlesByMode). When unset or 0, defers to bot.max_turns_per_window. Set to a positive integer to apply a different per-window turn limit to PR Ops threads only.",
	},
	"bot.pr_ops_token_cap_input": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT",
		Description: "PR Ops mode override for bot.token_cap_input (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_input. Set to a positive integer to apply a different per-thread input token cap to PR Ops threads only.",
	},
	"bot.pr_ops_token_cap_output": {
		Type:        FieldTypeInt64,
		EnvVar:      "SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT",
		Description: "PR Ops mode override for bot.token_cap_output (internal/bot/cost_cap.go:CostCapsByMode). When unset or 0, defers to bot.token_cap_output. Set to a positive integer to apply a different per-thread output token cap to PR Ops threads only.",
	},
	"bot.mention_aliases": {
		Type:        FieldTypeStringSlice,
		Default:     []string{"symphony"},
		EnvVar:      "SYMPHONY_BOT_MENTION_ALIASES",
		Description: "Aliases (without '@') that trigger the bot.",
	},
	"bot.allowed_authors": {
		Type:        FieldTypeStringSlice,
		Default:     nil,
		EnvVar:      "SYMPHONY_BOT_ALLOWED_AUTHORS",
		Description: "GitHub logins whose mentions are honored. Empty means repo-owner only.",
	},
	"bot.models": {
		Type:        FieldTypeStringMap,
		Default:     map[string]string{"opus": "claude-opus-4-7", "sonnet": "claude-sonnet-4-6"},
		EnvVar:      "",
		Description: "Map of mention model alias to full Claude model ID.",
	},
	"bot.model_qa": {
		Type:        FieldTypeString,
		Default:     "opus",
		EnvVar:      "SYMPHONY_MODEL_QA",
		Description: "Alias key from bot.models for the QA pool phase. Must be a key defined in bot.models (e.g. \"opus\"). SYMPHONY_MODEL_QA also accepts an alias value.",
	},
	"bot.model_review": {
		Type:        FieldTypeString,
		Default:     "opus",
		EnvVar:      "SYMPHONY_MODEL_REVIEW",
		Description: "Alias key from bot.models for the Review pool phase. Must be a key defined in bot.models (e.g. \"opus\"). SYMPHONY_MODEL_REVIEW also accepts an alias value.",
	},
	"bot.model_impl": {
		Type:        FieldTypeString,
		Default:     "sonnet",
		EnvVar:      "SYMPHONY_MODEL_IMPL",
		Description: "Alias key from bot.models for the Impl autonomous spawn. Must be a key defined in bot.models (e.g. \"sonnet\"). SYMPHONY_MODEL_IMPL also accepts an alias value.",
	},
	"bot.bot_name": {
		Type:        FieldTypeString,
		Required:    true,
		EnvVar:      "SYMPHONY_BOT_NAME",
		Description: "GitHub App bot login (without '[bot]' suffix).",
	},
	"bot.timeout": {
		Type:        FieldTypeDuration,
		Default:     0 * time.Second,
		EnvVar:      "SYMPHONY_BOT_TIMEOUT",
		Description: "Per-turn wall-clock budget for Q&A. Zero falls back to DefaultBotTimeout (5m).",
	},
	"bot.sandbox_pat": {
		Type:        FieldTypeString,
		Default:     "",
		EnvVar:      "SYMPHONY_SANDBOX_BOT_PAT",
		Description: "Fine-grained PAT used as the sandbox GH_TOKEN, overriding the installation token.",
	},
	"bot.bot_token": {
		Type:        FieldTypeString,
		Default:     "",
		EnvVar:      "GH_BOT_TOKEN",
		Description: "Fine-grained PAT for the bot account used to post the \"Symphony 起動\" start comment. Empty falls back to gh_classic_token (#471).",
	},

	// ─── runner section ──────────────────────────────────────────────────────
	"runner.claude_timeout": {
		Type:        FieldTypeDuration,
		Default:     30 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_CLAUDE_TIMEOUT",
		Description: "Hard wall-clock deadline for a claude run.",
	},
	"runner.idle_timeout": {
		Type:        FieldTypeDuration,
		Default:     5 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_IDLE_TIMEOUT",
		Description: "Kills a run after this long with no stdout activity.",
	},
	"runner.tool_idle_timeout": {
		Type:        FieldTypeDuration,
		Default:     15 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT",
		Description: "Extended idle tolerance during long tool calls.",
	},
	"runner.heartbeat_check_interval": {
		Type:        FieldTypeDuration,
		Default:     30 * time.Second,
		EnvVar:      "SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL",
		Description: "How often the heartbeat goroutine checks for idle/timeout.",
	},
	"runner.rate_limit_max_wait": {
		Type:        FieldTypeDuration,
		Default:     10 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_RATE_LIMIT_MAX_WAIT",
		Description: "Maximum time to wait when rate-limited before aborting.",
	},
	"runner.rate_limit_warning_window": {
		Type:        FieldTypeDuration,
		Default:     5 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_RATE_LIMIT_WARNING_WINDOW",
		Description: "Rolling window for counting rate-limit events before warning.",
	},
	"runner.rate_limit_warning_threshold": {
		Type:        FieldTypeInt,
		Default:     3,
		EnvVar:      "SYMPHONY_RUNNER_RATE_LIMIT_WARNING_THRESHOLD",
		Description: "Number of rate-limit events in the window before warning.",
	},
	"runner.rate_limit_reset_buffer": {
		Type:        FieldTypeDuration,
		Default:     10 * time.Second,
		EnvVar:      "SYMPHONY_RUNNER_RATE_LIMIT_RESET_BUFFER",
		Description: "Extra pause after a rate-limit reset before resuming dispatch.",
	},
	"runner.ci_push_grace": {
		Type:        FieldTypeDuration,
		Default:     10 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_CI_PUSH_GRACE",
		Description: "Grace window for CI push operations.",
	},
	"runner.stop_max_attempts": {
		Type:        FieldTypeInt,
		Default:     3,
		EnvVar:      "SYMPHONY_RUNNER_STOP_MAX_ATTEMPTS",
		Description: "Maximum stop-ci-check retries before converting to draft.",
	},
	"runner.pattern_explore_window": {
		Type:        FieldTypeInt,
		Default:     10,
		EnvVar:      "SYMPHONY_RUNNER_PATTERN_EXPLORE_WINDOW",
		Description: "Rolling window size for pattern exploration detection.",
	},
	"runner.pattern_explore_min_match": {
		Type:        FieldTypeInt,
		Default:     5,
		EnvVar:      "SYMPHONY_RUNNER_PATTERN_EXPLORE_MIN_MATCH",
		Description: "Minimum matches in the window to classify as explore mode.",
	},
	"runner.context_comment_limit": {
		Type:        FieldTypeInt,
		Default:     5,
		EnvVar:      "SYMPHONY_RUNNER_CONTEXT_COMMENT_LIMIT",
		Description: "Maximum recent comments included in the implementation context.",
	},
	"runner.context_comment_body_max_chars": {
		Type:        FieldTypeInt,
		Default:     1000,
		EnvVar:      "SYMPHONY_RUNNER_CONTEXT_COMMENT_BODY_MAX_CHARS",
		Description: "Character cap per comment body in the context.",
	},
	"runner.context_related_body_max_chars": {
		Type:        FieldTypeInt,
		Default:     200,
		EnvVar:      "SYMPHONY_RUNNER_CONTEXT_RELATED_BODY_MAX_CHARS",
		Description: "Character cap for related-issue bodies in the context.",
	},
	"runner.compact_threshold_tokens": {
		Type:        FieldTypeInt64,
		Default:     int64(120_000),
		EnvVar:      "SYMPHONY_RUNNER_COMPACT_THRESHOLD_TOKENS",
		Description: "Input token count that triggers a /compact preflight.",
	},
	"runner.compact_grace": {
		Type:        FieldTypeDuration,
		Default:     5 * time.Minute,
		EnvVar:      "SYMPHONY_RUNNER_COMPACT_GRACE",
		Description: "Watchdog grace period added when a PreCompact hook is detected.",
	},
	"runner.pool_compact_threshold_tokens": {
		Type:        FieldTypeInt64,
		Default:     int64(150_000),
		EnvVar:      "SYMPHONY_POOL_RESTART_THRESHOLD_TOKENS",
		Description: "Cumulative token count that triggers a /compact directive on a pool process.",
	},
	"runner.pool_idle_timeout_min": {
		Type:        FieldTypeInt,
		Default:     30,
		EnvVar:      "SYMPHONY_POOL_IDLE_TIMEOUT_MIN",
		Description: "Minutes a pool may sit without a turn before the idle sweeper destroys it.",
	},
	"runner.pool_max_size": {
		Type:        FieldTypeInt,
		Default:     8,
		EnvVar:      "SYMPHONY_POOL_MAX_SIZE",
		Description: "Maximum number of simultaneously alive pool processes.",
	},
	"runner.pool_drain_timeout_sec": {
		Type:        FieldTypeInt,
		Default:     30,
		EnvVar:      "SYMPHONY_POOL_DRAIN_TIMEOUT_SEC",
		Description: "Seconds to wait for a pool process to drain before forcing SIGTERM.",
	},
	"runner.pool_shutdown_grace_sec": {
		Type:        FieldTypeInt,
		Default:     10,
		EnvVar:      "SYMPHONY_POOL_SHUTDOWN_GRACE_SEC",
		Description: "SIGTERM→SIGKILL grace window for pool shutdown.",
	},
	"runner.pool_circuit_breaker_threshold": {
		Type:        FieldTypeInt,
		Default:     3,
		EnvVar:      "SYMPHONY_POOL_CB_THRESHOLD",
		Description: "Consecutive fallback failures that trip the per-key circuit breaker.",
	},
	"runner.pool_circuit_breaker_recovery_sec": {
		Type:        FieldTypeInt,
		Default:     60,
		EnvVar:      "SYMPHONY_POOL_CB_RECOVERY_SEC",
		Description: "Seconds a tripped breaker stays OPEN before moving to HALF_OPEN.",
	},
	"runner.pool_enabled": {
		Type:        FieldTypeBool,
		Default:     false,
		EnvVar:      "SYMPHONY_POOL_ENABLED",
		Description: "Gates the dispatcher's pool path.",
	},
	"runner.pool_max_process_age_min": {
		Type:        FieldTypeInt,
		Default:     50,
		EnvVar:      "SYMPHONY_POOL_MAX_PROCESS_AGE_MIN",
		Description: "Maximum wall-clock lifetime of a single pool process (minutes).",
	},
	"runner.pool_restart_on_mode_switch": {
		Type:        FieldTypeBool,
		Default:     false,
		EnvVar:      "SYMPHONY_POOL_RESTART_ON_MODE_SWITCH",
		Description: "Destroy the pool before the next turn when the incoming mention's quota mode differs.",
	},
	"runner.command_board_issue_numbers": {
		Type:        FieldTypeIntSlice,
		Default:     nil,
		EnvVar:      "SYMPHONY_BOT_COMMAND_BOARD_ISSUE_NUMBERS",
		Description: "Command-board issue numbers (back-compat, prefer runner.command_board_label).",
	},
	"runner.command_board_label": {
		Type:        FieldTypeString,
		Default:     "claude-command-board",
		EnvVar:      "SYMPHONY_BOT_COMMAND_BOARD_LABEL",
		Description: "GitHub label used for command-board detection.",
	},

	// ─── worktree_gc section ─────────────────────────────────────────────────
	"worktree_gc.enabled": {
		Type:        FieldTypeBool,
		Default:     true,
		EnvVar:      "SYMPHONY_WORKTREE_GC_ENABLED",
		Description: "Enable the periodic worktree GC scanner. Default true; initial runs use mode=dry_run so no deletions occur until the operator switches to mode=delete.",
	},
	"worktree_gc.mode": {
		Type:        FieldTypeString,
		Default:     "dry_run",
		EnvVar:      "SYMPHONY_WORKTREE_GC_MODE",
		Description: "GC scanner operating mode: 'dry_run' logs candidates and records gc_skipped events without removing anything; 'delete' performs actual removal.",
	},
	"worktree_gc.interval": {
		Type:        FieldTypeDuration,
		Default:     6 * time.Hour,
		EnvVar:      "SYMPHONY_WORKTREE_GC_INTERVAL",
		Description: "How often the worktree GC scanner runs. Default 6h.",
	},

	// ─── runner.retry sub-section ────────────────────────────────────────────
	"runner.retry.max_attempts": {
		Type:        FieldTypeInt,
		Default:     2,
		EnvVar:      "SYMPHONY_RUNNER_RETRY_MAX_ATTEMPTS",
		Description: "Maximum attempts per item (1 = no retry).",
	},
	"runner.retry.window_secs": {
		Type:        FieldTypeInt,
		Default:     86400,
		EnvVar:      "SYMPHONY_RUNNER_RETRY_WINDOW_SECS",
		Description: "Sliding window in seconds for max_per_window.",
	},
	"runner.retry.max_per_window": {
		Type:        FieldTypeInt,
		Default:     4,
		EnvVar:      "SYMPHONY_RUNNER_RETRY_MAX_PER_WINDOW",
		Description: "Maximum total attempts within the retry window.",
	},
}
