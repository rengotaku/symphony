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
// Q&A mode differs from the symphony flow in three load-bearing ways:
//   - --session-id <uuid> on the first call, --resume <uuid> afterwards, so
//     the conversation persists across mention events (parent #12 DL #7).
//   - No watchdog. Q&A turns are short (no Edit / Bash loops), so the
//     simpler timeout(1) wrapper around claude is enough; reproducing the
//     full watchdog from claude.go would add risk for no observable gain.
//   - No proxy startup, no PR validation, no metrics — the caller wires
//     only what Q&A needs.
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

// RunBot executes one Q&A turn inside the bubblewrap sandbox and returns
// the assistant's plain-text reply.
//
// It reuses sandbox.go's buildBwrapArgs so the bot inherits the same mount
// policy (DL13: targeted binds, no bulk ~/.claude or ~/.ssh) without having
// to re-derive the filesystem layout. The session is persisted to
// ClaudeProjectsDir (rw-bound) so the next mention can `--resume` it.
//
// #30 status: this runner is the Q&A / Issue Ops path. The prompt layer
// (internal/bot/prompt.go) emits mode-specific system roles, but actual
// write-capable execution (gh issue edit, addSubIssue mutation, git push)
// requires (a) a write-capable token in the sandbox — currently
// SandboxBotPAT is read-only by spec — and (b) for PR Ops, the streaming
// watchdog from runner/claude.go to handle long Edit/Bash loops without a
// 5-minute timeout. Both are follow-up sub-issues; this PR establishes the
// mode dispatch foundation only.
func RunBot(ctx context.Context, opts BotRunOptions) (BotRunResult, error) {
	if err := validateBotOpts(opts); err != nil {
		return BotRunResult{}, err
	}
	if opts.Cfg.SandboxBotPAT == "" {
		return BotRunResult{}, errors.New("bot run: SandboxBotPAT is empty (set SYMPHONY_SANDBOX_BOT_PAT to a read-only PAT)")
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

	sbCfg := sandboxConfig{
		WorktreePath: opts.WorktreePath,
		// Q&A mode injects a separate read-only PAT as GH_TOKEN. The
		// coding flow's SandboxPAT (push/PR-write) is intentionally NOT
		// referenced here so that even if claude ignores the prompt's
		// "MUST NOT git push" guidance, the credential itself rejects
		// state-changing GitHub operations.
		SandboxPAT:             opts.Cfg.SandboxBotPAT,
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
	}

	resolvedModel := ResolveModel(opts.Cfg, opts.ModelAlias)
	if _, err := fmt.Fprintf(logFile, "[bot] model_alias=%q resolved_model=%s\n", opts.ModelAlias, resolvedModel); err != nil {
		// Logging is best-effort; a write failure here must not abort the
		// run. The log file was just created above so this should never
		// realistically happen, but we guard anyway.
		_ = err
	}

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
