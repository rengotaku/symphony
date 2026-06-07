package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner"
	"symphony/internal/runner/ghtailer"
)

// ClaudeRunner abstracts the Q&A invocation of claude so the dispatcher can
// be unit-tested without bwrap or the network. Production wires
// (*BotRunner).Run, which calls runner.RunBot.
type ClaudeRunner interface {
	Run(ctx context.Context, in BotRunInput) (BotRunOutput, error)
}

// BotRunInput is the bot package's neutral input format. It carries the
// resolved per-thread state (worktree, session) plus the rendered prompt;
// session-mode (new vs resume) is implicit in IsResume.
//
// Streaming selects the long-running watchdog path inside runner.RunBot
// (PR-Ops style) instead of the default short-read wall-clock path. #77:
// orthogonal to role; the dispatcher derives it from Project v2 Status.
type BotRunInput struct {
	Thread       ThreadKey
	WorktreePath string
	SessionID    string
	IsResume     bool
	Prompt       string
	Streaming    bool

	// ModelAlias is the optional `:<suffix>` parsed from the mention. The
	// runner resolves it against cfg.GetStringMap("bot.models") (e.g. "opus" →
	// claude-opus-4-7). Empty means "no suffix supplied" — the runner
	// falls back to cfg.GetStringMap("bot.models")["sonnet"]. #55 keeps this propagation
	// unidirectional: nothing on the bot/runner side rewrites the field.
	ModelAlias string

	// PoolPhase carries pool.Phase.String() ("qa" / "review") when the
	// dispatcher routes a pool-path turn through the legacy on-demand
	// runner (e.g. the #221 fallback closure). When ModelAlias is empty
	// and PoolPhase is non-empty, the runner resolves the model via
	// runner.ResolvePoolPhaseModel(cfg, PoolPhase) instead of falling back
	// to the legacy Sonnet default — so a plain `@s` QA mention served by
	// the fallback path honours cfg.GetString("bot.model_qa") (#364 G1) the same as a
	// happy-path pool turn would. Empty preserves the legacy
	// ResolveModel(cfg, "") behavior.
	PoolPhase string

	// AppendSystemPrompt is passed as `--append-system-prompt` to claude when
	// non-empty. The dispatcher populates this with the Tasks comment URL (#145)
	// so In Progress runs have the task breakdown in their system context.
	AppendSystemPrompt string

	// ResumeFallback selects the #234 on-demand stream-json resume path
	// inside runner.RunBot. The pool dispatcher (#221) sets this to true
	// in the FallbackFunc closure so a pool-dead turn re-issues the
	// mention via `--resume` against the dead process's session
	// transcript. Default false preserves the classic Q&A / streaming
	// behavior.
	ResumeFallback bool

	// DisableEditing routes the turn into a discussion-only mode by
	// disallowing file edits and PR-write Bash patterns (#346). The
	// dispatcher sets this to true for command-board issues
	// (cfg.BotCommandBoardIssueNumbers) so the bot cannot make code
	// changes or create PRs even when the user explicitly asks for it.
	DisableEditing bool

	// DisableEditingParentIssue routes a parent-issue mention (#503) into
	// discussion-only mode using parentIssueDisallowedTools. Takes
	// precedence over DisableEditing when both are true.
	DisableEditingParentIssue bool

	// PermissionMode selects the claude CLI permission flags (#624).
	// "" (empty) → --dangerously-skip-permissions (default, back-compat).
	// "auto" → --permission-mode auto.
	// Derived from the issue's claude:auto-mode label by the dispatcher.
	PermissionMode string
}

// BotRunOutput is what the dispatcher needs back from a Q&A run: the reply
// text to post, plus the exit code for log fields and the token counts
// the cost-cap guard accumulates per thread (#21).
//
// NoAction surfaces the #50 salvage hook signal: claude exited without
// recording any GitHub/git write action (no `gh issue comment`, no
// `gh pr edit --body`, no `git push`). The dispatcher uses this in
// combination with errors.Is(err, runner.ErrBotRunNoAction) to decide
// between salvage retry and immediate fallback.
type BotRunOutput struct {
	Reply        string
	ExitCode     int
	InputTokens  int64
	OutputTokens int64
	NoAction     bool
}

// BotRunner is the production ClaudeRunner. It bridges bot-side state into
// runner.RunBot, which owns the bwrap + claude execution.
//
// LogDir defaults to <home>/.config/symphony/logs/bot when empty. Each run
// writes one log file there named with the thread key + comment id so a
// single thread's transcript is easy to grep across mentions.
type BotRunner struct {
	cfg     *config.Config
	home    string
	logDir  string
	timeout time.Duration

	// tokenSource mints a fresh GitHub App installation token just before
	// every bot run via InstallationTokenWithMinTTL(10m) (#76). Required
	// for all modes — the Q&A read-only PAT was retired with #76, so a
	// nil source means the dispatcher has nothing to put in the sandbox's
	// GH_TOKEN and the run aborts.
	tokenSource InstallationTokenSource

	// runFn is overridable for tests; production sets it to runner.RunBot.
	runFn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)

	// ghSink receives every `gh` invocation recorded by the sandbox PATH
	// shim (#416, sandbox/bin/gh) via the per-run action log. Nil disables
	// gh-call ingestion — Tail is then a no-op, matching the daemon-level
	// "metrics disabled" shape used elsewhere in this file.
	ghSink ghtailer.Recorder
}

// DefaultBotTimeout is the per-turn budget for the simple wall-clock
// path. Short-read workloads (Q&A, Backlog) stay well below the symphony
// flow's 30 minute claude timeout. Streaming runs bypass this and use
// cfg.Runner().ClaudeTimeout instead (the same hard cap the coding runner
// uses), because they drive long Edit / Bash / `make ci` loops that
// would otherwise be killed by 5 minutes — see Run() below for the
// dispatch.
const DefaultBotTimeout = 5 * time.Minute

// NewBotRunner wires a BotRunner against the host's home directory. cfg is
// retained because runner.RunBot reads Sandbox bind paths and timeouts off
// it.
func NewBotRunner(cfg *config.Config, home string) *BotRunner {
	return &BotRunner{
		cfg:     cfg,
		home:    home,
		logDir:  filepath.Join(home, ".config", "symphony", "logs", "bot"),
		timeout: DefaultBotTimeout,
	}
}

// WithRunFn overrides the underlying runner.RunBot call. Used by tests to
// avoid spawning bwrap.
func (r *BotRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *BotRunner {
	r.runFn = fn
	return r
}

// WithTimeout overrides DefaultBotTimeout. Tests use this to keep the
// timeout column in log lines deterministic.
func (r *BotRunner) WithTimeout(d time.Duration) *BotRunner {
	r.timeout = d
	return r
}

// WithTokenSource wires the GitHub App installation token mint hook used by
// every bot run (#76). Production passes the source built from
// bot.NewClient's http.Client; tests can pass a closure that returns a
// canned token. Required: Run() errors before bwrap when the source is nil
// so a misconfigured daemon never silently leaves the sandbox without
// GitHub credentials.
func (r *BotRunner) WithTokenSource(ts InstallationTokenSource) *BotRunner {
	r.tokenSource = ts
	return r
}

// WithGhCallSink wires the recorder that receives gh_invoke entries the
// sandbox PATH shim (#416) appends to the per-run action log. Production
// passes the daemon's *metrics.Recorder so each row lands in
// github_api_calls; tests can pass a fake. A nil sink is fine — Run() then
// skips the post-run tail entirely.
func (r *BotRunner) WithGhCallSink(rec ghtailer.Recorder) *BotRunner {
	r.ghSink = rec
	return r
}

// botInstallTokenMinTTL is the minimum lifetime the bot's sandbox GH_TOKEN
// must have left at launch. Long PR Ops loops (Edit / Bash / `make ci`)
// would otherwise see a token that ghinstallation refuses to refresh
// (refresh window = expiry - 1m) once the run blows past that boundary.
// 10 minutes was agreed in #73 as the safety margin and #76 forbids
// changing it without parent-issue agreement.
const botInstallTokenMinTTL = 10 * time.Minute

// Run executes one Q&A turn. It ensures the host-side claude session
// directory exists (chmod 700), pre-creates the #50 salvage state files
// (action log + no-action flag) under a per-run state dir, then delegates
// to runner.RunBot.
func (r *BotRunner) Run(ctx context.Context, in BotRunInput) (BotRunOutput, error) {
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	projectsDir, err := EnsureClaudeProjectsDir(r.home, in.WorktreePath)
	if err != nil {
		return BotRunOutput{}, fmt.Errorf("ensure claude projects dir: %w", err)
	}

	stateDir, actionLogPath, noActionFlagPath, err := ensureRunStateDir(r.home, in.Thread)
	if err != nil {
		return BotRunOutput{}, fmt.Errorf("ensure run state dir: %w", err)
	}
	// Clean up the per-run state dir on exit. Failures are swallowed: a
	// leftover empty file under run-state/ is harmless (the next run
	// generates a new unique dir name) and we'd rather not surface a cleanup
	// error after a successful Q&A turn.
	defer func() { _ = os.RemoveAll(stateDir) }()

	logPath := filepath.Join(r.logDir, botLogName(in))

	// #86: bot 経路でも claude hook の events.jsonl をホスト側 logs/bot/ に
	// 直接書き込む。SYMPHONY_EVENT_LOG が未設定だと log-event.sh が
	// $PWD/.symphony-events.jsonl にフォールバックし、worktree 直下を汚す
	// (rengotaku/symphony#86 で確認)。bot log と隣接させる:
	// logs/bot/<id>.log → logs/bot/<id>-events.jsonl。#201 で他の dispatcher
	// (clarify/ready) も同じヘルパーで漏れなく設定する。
	eventsLogPath, err := ensureEventsLogPath(logPath)
	if err != nil {
		return BotRunOutput{}, err
	}

	// Streaming runs use the watchdog inside runner.RunBot, which reads
	// idle/tool_idle/claude_timeout from cfg.Runner. opts.Timeout still has
	// to satisfy validateBotOpts (> 0); pass ClaudeTimeout here so a future
	// downgrade of streaming → simple (or a misrouted call) does not
	// silently inherit a 5-minute wall-clock.
	timeout := r.timeout
	if in.Streaming {
		timeout = r.cfg.Runner().ClaudeTimeout
	}

	// #76: every bot run drives the sandbox via the GitHub App's
	// installation token (Q&A read-only defense moved to author allowlist
	// #75). Mint with a 10m freshness floor so long-running streaming
	// loops do not run into a token that ghinstallation refuses to refresh
	// (refresh window = expiry - 1m).
	if r.tokenSource == nil {
		return BotRunOutput{}, fmt.Errorf("bot run: streaming=%t requires an installation token source; daemon must wire bot.NewInstallationTokenSource", in.Streaming)
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, botInstallTokenMinTTL)
	if mintErr != nil {
		return BotRunOutput{}, fmt.Errorf("mint installation token: %w", mintErr)
	}
	if installToken == "" {
		return BotRunOutput{}, fmt.Errorf("bot run: streaming=%t installation token mint returned empty string", in.Streaming)
	}
	// #77: under the unified work sandbox every bot run operates as the
	// App's [bot] identity. botGitIdentity returns empty strings when
	// BotName is unset so a misconfigured daemon falls back to the
	// worktree's inherited identity rather than silently attributing to
	// "[bot]" with no name.
	gitAuthorName, gitAuthorEmail := botGitIdentity(r.cfg.GetString("bot.bot_name"))

	res, err := r.runFn(ctx, runner.BotRunOptions{
		Cfg:                       r.cfg,
		Home:                      r.home,
		WorktreePath:              in.WorktreePath,
		ClaudeProjectsDir:         projectsDir,
		SessionID:                 in.SessionID,
		Resume:                    in.IsResume,
		Prompt:                    in.Prompt,
		LogPath:                   logPath,
		Timeout:                   timeout,
		Streaming:                 in.Streaming,
		ModelAlias:                in.ModelAlias,
		PoolPhase:                 in.PoolPhase,
		ActionLogPath:             actionLogPath,
		NoActionFlagPath:          noActionFlagPath,
		EventsLogPath:             eventsLogPath,
		InstallationToken:         installToken,
		GitAuthorName:             gitAuthorName,
		GitAuthorEmail:            gitAuthorEmail,
		AppendSystemPrompt:        in.AppendSystemPrompt,
		ResumeFallback:            in.ResumeFallback,
		DisableEditing:            in.DisableEditing,
		DisableEditingParentIssue: in.DisableEditingParentIssue,
		// #651: main worktree path is the sibling of the feat worktree.
		MainWorktreePath: filepath.Join(filepath.Dir(in.WorktreePath), "main"),
		// #624: pass issue-level permission mode through to the runner.
		PermissionMode: in.PermissionMode,
	})
	out := BotRunOutput{
		Reply:        res.Reply,
		ExitCode:     res.ExitCode,
		InputTokens:  res.InputTokens,
		OutputTokens: res.OutputTokens,
		NoAction:     res.NoAction,
	}
	// #416: drain the per-run action log into github_api_calls before the
	// deferred RemoveAll wipes the state dir. Tail is best-effort by design
	// (missing file / nil sink / parse errors → no-op), so we ignore its
	// return values and never fail the turn for a metrics-only failure.
	_, _ = ghtailer.Tail(ctx, r.ghSink, actionLogPath)
	if err != nil {
		return out, err
	}
	return out, nil
}

// ensureRunStateDir pre-creates the per-run state directory under
// <home>/.config/symphony/run-state/<thread>-<unix-nano>/ and the two
// empty files the #50 salvage hooks expect to find rw-bound at the
// matching path inside the sandbox. The unix-nano suffix keeps repeat
// mentions on the same thread from colliding when they race within the
// same second. Returns the dir + both file paths; the caller is
// responsible for cleaning the dir up via defer os.RemoveAll.
func ensureRunStateDir(home string, thread ThreadKey) (dir, actionLog, noActionFlag string, err error) {
	base := filepath.Join(home, ".config", "symphony", "run-state")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", "", fmt.Errorf("mkdir run-state base: %w", err)
	}
	dir = filepath.Join(base, fmt.Sprintf("%s-%d", safeFilename(thread.String()), time.Now().UnixNano()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("mkdir run state dir: %w", err)
	}
	actionLog = filepath.Join(dir, "action.log")
	if err := os.WriteFile(actionLog, nil, 0o600); err != nil {
		return "", "", "", fmt.Errorf("create action log: %w", err)
	}
	noActionFlag = filepath.Join(dir, "no_action.flag")
	if err := os.WriteFile(noActionFlag, nil, 0o600); err != nil {
		return "", "", "", fmt.Errorf("create no_action flag: %w", err)
	}
	return dir, actionLog, noActionFlag, nil
}

// botGitIdentity derives the (name, email) pair used as
// GIT_AUTHOR_*/GIT_COMMITTER_* inside the sandbox when the bot mints an
// installation token (#59). The shape mirrors GitHub's noreply convention
// for App bots so the resulting commits surface as the App in the PR UI.
//
// The canonical email format also includes a numeric user-id prefix
// (`<id>+<bot-name>[bot]@users.noreply.github.com`) that links the commit
// to the bot's profile. Resolving that ID requires an extra API call at
// startup and is intentionally out of scope here — the simpler form still
// satisfies the acceptance criterion "commit author is the bot identity"
// (name is correct, email is bot-shaped) and operators can override via
// the worktree's git config if they need profile linkage today.
//
// Empty botName returns empty strings; the runner-side gate then leaves
// GIT_* env vars unset, and the worktree's inherited identity wins. That
// is the safest fallback for a misconfigured daemon — better an obviously
// human-attributed commit than a silent attribution to "[bot]" with no
// name.
func botGitIdentity(botName string) (name, email string) {
	if botName == "" {
		return "", ""
	}
	tagged := botName + "[bot]"
	return tagged, tagged + "@users.noreply.github.com"
}

// botLogName returns a per-thread / per-mention log file name. The unix
// timestamp suffix ensures repeated mentions on the same thread do not
// overwrite each other's log files.
func botLogName(in BotRunInput) string {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	safe := safeFilename(in.Thread.String())
	return fmt.Sprintf("%s-%s.log", safe, ts)
}

// ensureEventsLogPath pre-creates an empty events.jsonl file alongside
// logPath (replacing the extension with "-events.jsonl"). The path is what
// the dispatcher passes as BotRunOptions.EventsLogPath so log-event.sh
// inside the sandbox writes here instead of falling back to
// $PWD/.symphony-events.jsonl (#86 / #201). Returns the host path on
// success; callers propagate any I/O error upward so the dispatcher can
// surface a setup failure instead of leaking events into the worktree.
func ensureEventsLogPath(logPath string) (string, error) {
	eventsLogPath := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + "-events.jsonl"
	if err := os.MkdirAll(filepath.Dir(eventsLogPath), 0o700); err != nil {
		return "", fmt.Errorf("mkdir events log dir: %w", err)
	}
	if err := os.WriteFile(eventsLogPath, nil, 0o600); err != nil {
		return "", fmt.Errorf("create events log: %w", err)
	}
	return eventsLogPath, nil
}

// safeFilename collapses path separators and other shell-meaningful chars
// in a thread key ("owner/repo#42") to underscores for filesystem use.
func safeFilename(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			out = append(out, c)
		case c == '-' || c == '.':
			out = append(out, c)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
