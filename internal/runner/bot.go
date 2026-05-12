package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"symphony/internal/config"
)

// BotRunOptions configures a single Q&A invocation of `claude -p` from the
// bot pipeline. All fields are required unless documented otherwise.
//
// Q&A / Issue Ops differs from the symphony flow in three load-bearing ways:
//   - --session-id <uuid> on the first call, --resume <uuid> afterwards, so
//     the conversation persists across mention events (parent #12 DL #7).
//   - No watchdog. Q&A / Issue Ops turns are short, so the simpler timeout(1)
//     wrapper around claude is enough; reproducing the full watchdog from
//     claude.go would add risk for no observable gain.
//   - No proxy startup, no PR validation, no metrics — the caller wires
//     only what Q&A needs.
//
// PR Ops (#58) is the exception: Mode == "pr_ops" switches RunBot to the
// streaming-watchdog path used by the coding runner so that long Edit / Bash
// / `make ci` loops are not killed by a 5-minute wall-clock. The PR Ops path
// reads idle_timeout / tool_idle_timeout / heartbeat_check_interval /
// claude_timeout from opts.Cfg.Runner; opts.Timeout is ignored for that
// mode (the dispatcher still sets it to keep validateBotOpts happy and so
// stale call sites that haven't been updated do not silently get a 0 cap).
type BotRunOptions struct {
	Cfg               *config.Config
	Home              string
	WorktreePath      string
	ClaudeProjectsDir string // host path to ~/.claude/projects/<cwd-hash>/
	SessionID         string // UUID assigned to the thread by SessionManager
	Resume            bool   // false → --session-id (first turn); true → --resume
	Prompt            string // sent to claude over stdin
	LogPath           string // host path; stream-json + stderr are tee'd here
	Timeout           time.Duration

	// Mode picks the sandbox CLAUDE.md ro-bound onto ~/.claude/CLAUDE.md:
	//   "issue_ops" → CLAUDE-issue-ops.md
	//   "pr_ops"    → CLAUDE-pr-ops.md
	//   "" / other  → CLAUDE-qa.md (read-only fallback — same rationale as
	//   before: misrouting to a more permissive role would be far worse
	//   than misrouting to read-only Q&A)
	// Bind paths resolve under <Home>/.config/symphony/sandbox/. Each
	// CLAUDE-<mode>.md @imports its specific rules/<mode>-role.md so the
	// dispatcher does not have to overlay role.md inside the ro-bound
	// rules dir (#52: bwrap forbids creating files under ro-bound parents).
	Mode string

	// ActionLogPath / NoActionFlagPath wire the #50 salvage hooks. Both
	// must be pre-existing empty files on the host (caller pre-creates
	// them via the bot dispatcher's per-run state dir). When both are
	// non-empty the run records GitHub/git write actions in ActionLogPath
	// and the Stop hook writes "1\n" to NoActionFlagPath when no action
	// occurred. When either is empty the salvage path is inactive — empty
	// Reply continues to surface as an error so the dispatcher's existing
	// "claude run" fallback fires without modification.
	ActionLogPath    string
	NoActionFlagPath string

	// ModelAlias is the `:<suffix>` parsed from the bot mention (e.g.
	// "opus", "sonnet"). RunBot resolves it via ResolveModel(Cfg,
	// ModelAlias) and passes the result to `claude -p --model`. Empty
	// means "no suffix supplied" → ResolveModel returns the configured
	// Sonnet entry, preserving the pre-#55 default.
	ModelAlias string

	// InstallationToken is the GitHub App installation token minted by the
	// dispatcher just before the run starts (#59). When non-empty it
	// replaces the read-only SandboxBotPAT as the sandbox's GH_TOKEN so
	// `gh issue edit` / `gh pr edit` / `git push` inside the sandbox run
	// as the App's [bot] user. Required for Issue Ops / PR Ops modes,
	// MUST be empty for Q&A — RunBot enforces both directions so a
	// silent fallback can never give Q&A write credentials.
	InstallationToken string

	// GitAuthorName / GitAuthorEmail set GIT_AUTHOR_* / GIT_COMMITTER_*
	// inside the sandbox so PR Ops commits are attributed to the App's
	// [bot] identity even when the worktree's git config points at a
	// human operator. Empty in Q&A / Issue Ops where no commits happen.
	GitAuthorName  string
	GitAuthorEmail string
}

// BotRunResult holds what the bot pipeline needs back from a Q&A run.
//
// Reply is the assistant's plain-text answer, suitable to post verbatim to
// GitHub. ExitCode is propagated so the caller can distinguish "claude said
// no" from "claude crashed". RawResult is the type=result stream-json line
// when present, kept for future metrics integration.
//
// InputTokens / OutputTokens come from the JSON envelope `claude -p
// --output-format json` emits. The bot's cost-cap guard accumulates them
// per thread (#21); when the run did not produce parseable JSON they
// remain zero, which is treated as "no usage info" upstream.
type BotRunResult struct {
	Reply        string
	ExitCode     int
	RawResult    []byte
	InputTokens  int64
	OutputTokens int64

	// NoAction is true when the #50 salvage hook reported that claude
	// finished without recording any GitHub/git write action (the
	// SYMPHONY_NO_ACTION_FLAG file is non-empty). Always false when
	// NoActionFlagPath was not configured; the bot dispatcher uses this
	// to decide whether the empty Reply path warrants a salvage retry.
	NoAction bool
}

// ErrBotRunTimeout signals that timeout(1) killed claude before it produced
// a response. Wrapped so callers can errors.Is against it for the user-facing
// "応答生成に失敗しました" comment without hard-coding a string compare.
var ErrBotRunTimeout = errors.New("bot claude run timed out")

// ErrBotRunNoAction signals that claude exited successfully with an empty
// reply AND the #50 salvage hook detected no GitHub/git write action. The
// bot dispatcher uses errors.Is to distinguish this salvageable error from
// a hard error (timeout, crash) and attempt a single resume-retry before
// posting the fallback comment.
var ErrBotRunNoAction = errors.New("bot claude run produced no reply and no action")

// RunBot executes one bot turn inside the bubblewrap sandbox and returns
// the assistant's plain-text reply.
//
// It reuses sandbox.go's buildBwrapArgs so the bot inherits the same mount
// policy (DL13: targeted binds, no bulk ~/.claude or ~/.ssh) without having
// to re-derive the filesystem layout. The session is persisted to
// ClaudeProjectsDir (rw-bound) so the next mention can `--resume` it.
//
// Mode dispatch:
//   - "" / "qa" / "issue_ops" → output-format json + wall-clock timeout(1)
//     (the original Q&A path; short-read workloads).
//   - "pr_ops" (#58) → output-format stream-json + idle/tool_idle watchdog
//     (long Edit / Bash / make ci workloads that would otherwise be killed
//     by the 5-minute wall-clock).
func RunBot(ctx context.Context, opts BotRunOptions) (BotRunResult, error) {
	if err := validateBotOpts(opts); err != nil {
		return BotRunResult{}, err
	}
	if opts.Cfg.SandboxBotPAT == "" {
		return BotRunResult{}, errors.New("bot run: SandboxBotPAT is empty (set SYMPHONY_SANDBOX_BOT_PAT to a read-only PAT)")
	}
	// #59: Issue Ops / PR Ops require a write-capable installation token so
	// `gh issue edit` / `gh pr edit` / `git push` work without a long-lived
	// PAT. Q&A MUST NOT carry the install token (defense-in-depth: a
	// runaway Q&A claude with the App's write rights would defeat the
	// read-only PAT split). Both directions are hard errors so neither
	// shape can silently degrade.
	switch opts.Mode {
	case "issue_ops", "pr_ops":
		if opts.InstallationToken == "" {
			return BotRunResult{}, fmt.Errorf("bot run: mode=%s requires an installation token (write credential); did the dispatcher fail to mint?", opts.Mode)
		}
	default:
		if opts.InstallationToken != "" {
			return BotRunResult{}, fmt.Errorf("bot run: mode=%q must not carry an installation token (Q&A is read-only)", opts.Mode)
		}
	}

	if err := os.MkdirAll(filepath.Dir(opts.LogPath), 0o700); err != nil {
		return BotRunResult{}, fmt.Errorf("mkdir log dir: %w", err)
	}
	logFile, err := os.Create(opts.LogPath)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("create log file: %w", err)
	}
	defer func() { _ = logFile.Close() }()

	// ContextFile is a hard requirement of buildBwrapArgs (it always emits
	// `--ro-bind <ContextFile> <ContextFile>`). Reusing the prompt content
	// here keeps the sandbox-side /tmp tidy and gives claude a readable
	// transcript at a stable path if it ever needs to re-inspect the
	// trigger context — but the prompt is also piped over stdin so claude
	// sees it immediately without reading the file.
	ctxFile, cleanup, err := writeBotContextFile(opts.Prompt)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("write bot context file: %w", err)
	}
	defer cleanup()

	sandboxBaseDir := filepath.Join(opts.Home, ".config", "symphony", "sandbox")
	rulesDir := filepath.Join(sandboxBaseDir, "rules")
	skillCacheDir := filepath.Join(opts.Home, ".config", "symphony", "sandbox-cache", "skills")
	claudeMdPath := filepath.Join(sandboxBaseDir, botClaudeMdFile(opts.Mode))

	// #59: For Issue Ops / PR Ops the sandbox's GH_TOKEN is the GitHub App
	// installation token (write-capable, attributed to the App's [bot]
	// identity). For Q&A it is the read-only SandboxBotPAT — the defense-
	// in-depth split that prevents a hallucinating Q&A claude from
	// pushing commits or editing issues even if the prompt is ignored.
	// The selection happens once here so neither path can leak through to
	// the other (the validation block above also guards each direction).
	sandboxGHToken := opts.Cfg.SandboxBotPAT
	if opts.InstallationToken != "" {
		sandboxGHToken = opts.InstallationToken
	}

	sbCfg := sandboxConfig{
		WorktreePath:           opts.WorktreePath,
		SandboxPAT:             sandboxGHToken,
		Home:                   opts.Home,
		CacheDirs:              opts.Cfg.Sandbox.CacheDirs,
		RoBinds:                opts.Cfg.Sandbox.RoBinds,
		MiseTrustedConfigPaths: opts.Cfg.Sandbox.MiseTrustedConfigPaths,
		ContextFile:            ctxFile,
		ClaudeProjectsDir:      opts.ClaudeProjectsDir,
		RulesDir:               rulesDir,
		SkillCacheDir:          skillCacheDir,
		ClaudeMdPath:           claudeMdPath,
		ActionLogPath:          opts.ActionLogPath,
		NoActionFlagPath:       opts.NoActionFlagPath,
		GitAuthorName:          opts.GitAuthorName,
		GitAuthorEmail:         opts.GitAuthorEmail,
	}

	resolvedModel := ResolveModel(opts.Cfg, opts.ModelAlias)
	if _, err := fmt.Fprintf(logFile, "[bot] model_alias=%q resolved_model=%s mode=%q\n", opts.ModelAlias, resolvedModel, opts.Mode); err != nil {
		// Logging is best-effort; a write failure here must not abort the
		// run. The log file was just created above so this should never
		// realistically happen, but we guard anyway.
		_ = err
	}

	if opts.Mode == "pr_ops" {
		return runBotStreaming(ctx, opts, logFile, sbCfg, resolvedModel)
	}
	return runBotSimple(ctx, opts, logFile, sbCfg, resolvedModel)
}

// runBotSimple is the original Q&A / Issue Ops path: `claude -p
// --output-format json` wrapped in `timeout(1)`. Reply / usage are parsed
// from the single JSON envelope claude emits on stdout.
func runBotSimple(ctx context.Context, opts BotRunOptions, logFile *os.File, sbCfg sandboxConfig, resolvedModel string) (BotRunResult, error) {
	bwrapArgs := buildBwrapArgs(sbCfg)
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", opts.Timeout.Seconds()),
		"claude", "-p",
		// JSON output gives us the assistant text alongside `usage` token
		// counts so the bot's cost-cap guard (#21) can accumulate spend
		// per thread without spinning up the full stream-json watchdog.
		"--output-format", "json",
		"--dangerously-skip-permissions",
		"--model", resolvedModel,
	)
	if opts.Resume {
		bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
	} else {
		bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
	}

	cmd := exec.CommandContext(ctx, "bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = strings.NewReader(opts.Prompt)
	var stdout bytes.Buffer
	cmd.Stdout = io.MultiWriter(&stdout, logFile)
	cmd.Stderr = logFile

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	reply, in, out := parseBotJSONResponse(raw)
	res := BotRunResult{
		Reply:        reply,
		ExitCode:     exitCode,
		RawResult:    raw,
		InputTokens:  in,
		OutputTokens: out,
	}
	// Populate NoAction from the salvage flag file regardless of exit code
	// so the dispatcher can inspect "did claude self-act?" even when
	// timeout/crash also took the run down. Read failure is treated as
	// "couldn't tell" (NoAction stays false) — failing closed here would
	// trigger spurious salvage retries.
	if opts.NoActionFlagPath != "" {
		if data, readErr := os.ReadFile(opts.NoActionFlagPath); readErr == nil {
			res.NoAction = len(bytes.TrimSpace(data)) > 0
		}
	}
	if exitCode == 124 {
		return res, fmt.Errorf("%w (timeout=%s)", ErrBotRunTimeout, opts.Timeout)
	}
	if runErr != nil {
		return res, fmt.Errorf("bot claude run: exit=%d: %w", exitCode, runErr)
	}
	if res.Reply == "" {
		// When the salvage hooks are configured, distinguish two empty-reply
		// shapes so the dispatcher can decide whether to retry:
		//   - NoAction == true  → ErrBotRunNoAction (salvageable: retry once)
		//   - NoAction == false → no error (claude self-acted via Bash; the
		//     user already sees an action on GitHub, so the dispatcher does
		//     not need to post anything)
		// When the salvage hooks are NOT configured (legacy path / coding
		// flow / tests that don't set the flag), preserve the historical
		// "empty reply is an error" behavior so existing fallback wiring
		// stays unchanged.
		if opts.NoActionFlagPath == "" {
			return res, fmt.Errorf("bot claude run: empty reply (exit=%d)", exitCode)
		}
		if res.NoAction {
			return res, fmt.Errorf("%w (exit=%d)", ErrBotRunNoAction, exitCode)
		}
	}
	return res, nil
}

// runBotStreaming is the PR Ops path (#58): `claude -p --output-format
// stream-json` driven by the coding runner's streaming watchdog so a long
// Edit / Bash / `make ci` loop is governed by idle_timeout +
// tool_idle_timeout instead of a single wall-clock cap.
//
// claude_timeout (cfg.Runner.ClaudeTimeout) is retained as the outer
// timeout(1) hard cap so a stuck process cannot run forever even if the
// watchdog itself misbehaves.
//
// patternMonitor and countModifiedFiles are intentionally disabled here:
// the bot is given a discrete PR-Ops task with no exploration phase, and
// its worktree is the PR branch (modifications are expected), so neither
// signal carries the same meaning as in the coding flow.
func runBotStreaming(ctx context.Context, opts BotRunOptions, logFile *os.File, sbCfg sandboxConfig, resolvedModel string) (BotRunResult, error) {
	runnerCfg := opts.Cfg.Runner

	bwrapArgs := buildBwrapArgs(sbCfg)
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", runnerCfg.ClaudeTimeout.Seconds()),
		"claude", "-p",
		"--output-format", "stream-json",
		"--verbose",                  // required by claude CLI when --print is combined with stream-json
		"--include-partial-messages", // SSE chunks keep lastActivity fresh during long assistant generation
		"--dangerously-skip-permissions",
		"--model", resolvedModel,
	)
	if opts.Resume {
		bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
	} else {
		bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
	}

	cmd := exec.CommandContext(ctx, "bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = strings.NewReader(opts.Prompt)
	cmd.Stderr = logFile
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return BotRunResult{}, fmt.Errorf("bot claude run: stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return BotRunResult{}, fmt.Errorf("bot claude run: start bwrap: %w", err)
	}

	debugPath := opts.LogPath + ".debug.txt"
	sres := runClaudeStreamingLoop(cmd, stdoutPipe, runnerCfg, logFile, streamingLoopOptions{
		debugPath: debugPath,
	})
	runErr := cmd.Wait()

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	reply, in, out := parseBotJSONResponse(sres.rawResponse)
	res := BotRunResult{
		Reply:        reply,
		ExitCode:     exitCode,
		RawResult:    sres.rawResponse,
		InputTokens:  in,
		OutputTokens: out,
	}
	if opts.NoActionFlagPath != "" {
		if data, readErr := os.ReadFile(opts.NoActionFlagPath); readErr == nil {
			res.NoAction = len(bytes.TrimSpace(data)) > 0
		}
	}

	// Surface watchdog-driven kills with ErrBotRunTimeout so the dispatcher's
	// existing fallback wiring (post "応答生成に失敗しました") fires the same
	// way it does for the Q&A timeout(1) path. heartbeat_killed (idle /
	// tool_idle exceeded) is functionally a timeout from the dispatcher's
	// perspective; rate_limit_exceeded is a separate signal but the bot's
	// caller does not yet branch on it, so map it to a generic error.
	if sres.heartbeatKilled {
		return res, fmt.Errorf("%w (idle_timeout=%s tool_idle_timeout=%s)",
			ErrBotRunTimeout, runnerCfg.IdleTimeout, runnerCfg.ToolIdleTimeout)
	}
	if exitCode == 124 {
		return res, fmt.Errorf("%w (claude_timeout=%s)", ErrBotRunTimeout, runnerCfg.ClaudeTimeout)
	}
	if sres.rateLimitExceeded {
		return res, fmt.Errorf("bot claude run: rate limit exceeded (threshold=%s)", runnerCfg.RateLimitMaxWait)
	}
	if runErr != nil {
		return res, fmt.Errorf("bot claude run: exit=%d: %w", exitCode, runErr)
	}
	if sres.isError {
		return res, fmt.Errorf("bot claude run: claude reported error in output")
	}
	if res.Reply == "" {
		if opts.NoActionFlagPath == "" {
			return res, fmt.Errorf("bot claude run: empty reply (exit=%d)", exitCode)
		}
		if res.NoAction {
			return res, fmt.Errorf("%w (exit=%d)", ErrBotRunNoAction, exitCode)
		}
	}
	return res, nil
}

// botJSONEnvelope mirrors the top-level shape of `claude -p
// --output-format json`. `result` is the assistant's plain text reply
// when the run succeeded; `usage` carries the token counts the cost-cap
// guard cares about. Any other field is ignored — we deliberately do not
// fail the run when the schema evolves on Anthropic's side.
type botJSONEnvelope struct {
	Result  string `json:"result"`
	IsError bool   `json:"is_error"`
	Usage   struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
}

// parseBotJSONResponse extracts the reply text and usage tokens from
// `claude -p --output-format json` output. Falls back to treating the
// raw output as the reply when JSON parsing fails so a CLI quirk does
// not blackhole an otherwise-good run.
func parseBotJSONResponse(raw []byte) (reply string, inputTokens, outputTokens int64) {
	if len(raw) == 0 {
		return "", 0, 0
	}
	var env botJSONEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return strings.TrimSpace(string(raw)), 0, 0
	}
	return strings.TrimSpace(env.Result), env.Usage.InputTokens, env.Usage.OutputTokens
}

func validateBotOpts(opts BotRunOptions) error {
	if opts.Cfg == nil {
		return errors.New("bot run: cfg is nil")
	}
	if opts.Home == "" {
		return errors.New("bot run: home is empty")
	}
	if opts.WorktreePath == "" {
		return errors.New("bot run: worktree path is empty")
	}
	if opts.ClaudeProjectsDir == "" {
		return errors.New("bot run: claude projects dir is empty")
	}
	if opts.SessionID == "" {
		return errors.New("bot run: session id is empty")
	}
	if opts.Prompt == "" {
		return errors.New("bot run: prompt is empty")
	}
	if opts.LogPath == "" {
		return errors.New("bot run: log path is empty")
	}
	if opts.Timeout <= 0 {
		return errors.New("bot run: timeout must be positive")
	}
	return nil
}

// botClaudeMdFile maps a bot Mode (string form) to the CLAUDE.md file
// under <sandboxDir>/. Unknown / empty modes fall back to the Q&A
// CLAUDE.md, which is the read-only safe default — a runaway claude with
// PR Ops privileges in a Backlog thread (or vice versa) would be far
// worse than a claude that refuses to act because it loaded the Q&A
// CLAUDE.md.
func botClaudeMdFile(mode string) string {
	switch mode {
	case "issue_ops":
		return "CLAUDE-issue-ops.md"
	case "pr_ops":
		return "CLAUDE-pr-ops.md"
	default:
		return "CLAUDE-qa.md"
	}
}

// writeBotContextFile materialises the prompt as a temp file so it can be
// ro-bound into the sandbox via sandboxConfig.ContextFile (which is a hard
// requirement of buildBwrapArgs). The cleanup func unlinks the file when
// the run finishes; it is a no-op when called more than once.
func writeBotContextFile(prompt string) (path string, cleanup func(), err error) {
	f, err := os.CreateTemp("", "symphony-bot-context-*.md")
	if err != nil {
		return "", func() {}, err
	}
	if _, err := f.WriteString(prompt); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", func() {}, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", func() {}, err
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}
