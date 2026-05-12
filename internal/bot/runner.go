package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner"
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
// Mode reaches the runner so it can ro-bind the mode-specific role file
// (~/.claude/rules/role.md) into the sandbox. Empty Mode falls back to the
// Q&A role — the safest choice when the dispatcher could not resolve a
// Project v2 Status.
type BotRunInput struct {
	Thread       ThreadKey
	WorktreePath string
	SessionID    string
	IsResume     bool
	Prompt       string
	Mode         Mode

	// ModelAlias is the optional `:<suffix>` parsed from the mention. The
	// runner resolves it against cfg.BotModels (e.g. "opus" →
	// claude-opus-4-7). Empty means "no suffix supplied" — the runner
	// falls back to cfg.BotModels["sonnet"]. #55 keeps this propagation
	// unidirectional: nothing on the bot/runner side rewrites the field.
	ModelAlias string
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
	// each Issue Ops / PR Ops run (#59). nil → no install token injected,
	// only the read-only SandboxBotPAT reaches the sandbox; that matches
	// historical Q&A-only deployments and is enforced in Run() to forbid
	// write-mode dispatch without a token source.
	tokenSource InstallationTokenSource

	// runFn is overridable for tests; production sets it to runner.RunBot.
	runFn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)
}

// DefaultBotTimeout is the per-Q&A-turn budget. Q&A / Issue Ops turns are
// short reads, so this is well below the symphony flow's 30 minute claude
// timeout. PR Ops bypasses this and uses cfg.Runner.ClaudeTimeout instead
// (the same hard cap the coding runner uses), because PR Ops drives long
// Edit / Bash / make ci loops that would otherwise be killed by 5 minutes
// — see Run() below for the per-mode dispatch.
const DefaultBotTimeout = 5 * time.Minute

// NewBotRunner wires a BotRunner against the host's home directory. cfg is
// retained because runner.RunBot needs Sandbox / SandboxPAT settings.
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
// Issue Ops / PR Ops (#59). Production passes the source built from
// bot.NewClient's http.Client; tests can pass a closure that returns a
// canned token. Nil disables write-mode dispatch (Run errors before bwrap
// starts) so a misconfigured daemon never silently skips the credential.
func (r *BotRunner) WithTokenSource(ts InstallationTokenSource) *BotRunner {
	r.tokenSource = ts
	return r
}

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

	// PR Ops uses the streaming watchdog inside runner.RunBot, which reads
	// idle/tool_idle/claude_timeout from cfg.Runner. opts.Timeout still has
	// to satisfy validateBotOpts (> 0); pass ClaudeTimeout here so a future
	// downgrade of pr_ops to the simple path (or a misrouted call) does not
	// silently inherit a 5-minute wall-clock.
	timeout := r.timeout
	if in.Mode == ModePROps {
		timeout = r.cfg.Runner.ClaudeTimeout
	}

	// #59: mint an installation token for Issue Ops / PR Ops so the sandbox
	// drives GitHub writes as the App's [bot] identity instead of a long-
	// lived write PAT. Q&A intentionally skips the mint — the runner-side
	// validation gate ensures Q&A cannot carry a write token even if a
	// future caller wires it.
	var (
		installToken   string
		gitAuthorName  string
		gitAuthorEmail string
	)
	if in.Mode == ModeIssueOps || in.Mode == ModePROps {
		if r.tokenSource == nil {
			return BotRunOutput{}, fmt.Errorf("bot run: mode=%s requires an installation token source; daemon must wire bot.NewInstallationTokenSource", in.Mode)
		}
		tok, mintErr := r.tokenSource.InstallationToken(ctx)
		if mintErr != nil {
			return BotRunOutput{}, fmt.Errorf("mint installation token: %w", mintErr)
		}
		if tok == "" {
			return BotRunOutput{}, fmt.Errorf("bot run: mode=%s installation token mint returned empty string", in.Mode)
		}
		installToken = tok
		gitAuthorName, gitAuthorEmail = botGitIdentity(r.cfg.BotName)
	}

	res, err := r.runFn(ctx, runner.BotRunOptions{
		Cfg:               r.cfg,
		Home:              r.home,
		WorktreePath:      in.WorktreePath,
		ClaudeProjectsDir: projectsDir,
		SessionID:         in.SessionID,
		Resume:            in.IsResume,
		Prompt:            in.Prompt,
		LogPath:           logPath,
		Timeout:           timeout,
		Mode:              string(in.Mode),
		ModelAlias:        in.ModelAlias,
		ActionLogPath:     actionLogPath,
		NoActionFlagPath:  noActionFlagPath,
		InstallationToken: installToken,
		GitAuthorName:     gitAuthorName,
		GitAuthorEmail:    gitAuthorEmail,
	})
	out := BotRunOutput{
		Reply:        res.Reply,
		ExitCode:     res.ExitCode,
		InputTokens:  res.InputTokens,
		OutputTokens: res.OutputTokens,
		NoAction:     res.NoAction,
	}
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
