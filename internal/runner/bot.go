package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"symphony/internal/config"
	"symphony/internal/proxy"
	"symphony/internal/runner/sessionlimit"
)

// BotRunOptions configures a single invocation of `claude -p` from the bot
// pipeline. All fields are required unless documented otherwise.
//
// The bot path differs from the coding flow in three load-bearing ways:
//   - --session-id <uuid> on the first call, --resume <uuid> afterwards, so
//     the conversation persists across mention events (parent #12 DL #7).
//   - The unified sandbox CLAUDE.md is ro-bound onto ~/.claude/CLAUDE.md
//     (#77 work sandbox unification). There is no per-role file swap.
//   - No proxy startup, no PR validation, no metrics — the caller wires
//     only what the bot needs.
//
// Streaming selects the long-running watchdog path (output-format
// stream-json + idle/tool_idle watchdog) instead of the default
// output-format json + timeout(1) wall-clock. The dispatcher sets it true
// for In Review (PR Ops) so long Edit / Bash / `make ci` loops are not
// killed by a 5-minute wall-clock; for Backlog and Q&A it stays false. The
// streaming path reads idle_timeout / tool_idle_timeout /
// heartbeat_check_interval / claude_timeout from opts.Cfg.Runner; opts.Timeout
// is ignored when Streaming is true (the dispatcher still sets it to keep
// validateBotOpts happy).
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

	// Streaming switches between the simple wall-clock path (false) and
	// the streaming watchdog path (true). #77: orthogonal to role; the
	// dispatcher derives it from Project v2 Status (In Review → true).
	Streaming bool

	// ResumeFallback selects the #234 on-demand resume path: claude is
	// spawned in stream-json bidirectional mode with --resume so the pool
	// dispatcher (#221) can re-issue a mention that an interrupted pool
	// process left unanswered. The path transparently consumes the
	// "Continue from where you left off." → "No response requested."
	// auto-inject turn that claude emits when resuming a session whose
	// jsonl tail has an unanswered user message (PoC #233), and surfaces
	// the actual mention response. When true, Streaming is ignored.
	// Resume is also ignored: the path always uses --resume on disk and
	// falls back to --session-id when the transcript does not yet exist.
	ResumeFallback bool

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

	// EventsLogPath is the host path of the per-run claude hook events
	// jsonl. Pre-created empty file; rw-bound into the sandbox and
	// exported as SYMPHONY_EVENT_LOG so log-event.sh appends here instead
	// of falling back to the worktree-local default (which previously
	// littered every bot worktree with `.symphony-events.jsonl`). Empty
	// means "do not wire events" — buildBwrapArgs skips the bind so
	// existing tests that don't set this stay unaffected.
	EventsLogPath string

	// ModelAlias is the `:<suffix>` parsed from the bot mention (e.g.
	// "opus", "sonnet"). RunBot resolves it via ResolveModel(Cfg,
	// ModelAlias) and passes the result to `claude -p --model`. Empty
	// means "no suffix supplied" → ResolveModel returns the configured
	// Sonnet entry, preserving the pre-#55 default.
	ModelAlias string

	// PoolPhase carries pool.Phase.String() ("qa" / "review") for turns
	// that the pool dispatcher (#221) routes through this legacy runner via
	// its FallbackFunc closure. When ModelAlias is empty and PoolPhase is
	// non-empty, RunBot resolves the model via ResolvePoolPhaseModel(Cfg,
	// PoolPhase) instead of ResolveModel(Cfg, "") — so a `@s` QA mention
	// served by the fallback path honours cfg.GetString("bot.model_qa") (#364 G1). Empty
	// preserves the legacy ResolveModel(Cfg, "") behavior for any caller
	// that does not know about pool phases.
	PoolPhase string

	// InstallationToken is the GitHub App installation token minted by the
	// dispatcher just before the run starts via
	// InstallationTokenWithMinTTL(10m) (#76). It becomes the sandbox's
	// GH_TOKEN for every bot run — Q&A no longer takes a separate
	// read-only PAT (read-only defense is provided by the author allowlist
	// #75). Empty token is a hard error so a misconfigured dispatcher can
	// never silently leave the sandbox without GitHub credentials.
	InstallationToken string

	// GitAuthorName / GitAuthorEmail set GIT_AUTHOR_* / GIT_COMMITTER_*
	// inside the sandbox so bot commits are attributed to the App's [bot]
	// identity even when the worktree's git config points at a human
	// operator.
	GitAuthorName  string
	GitAuthorEmail string

	// AppendSystemPrompt is passed as `--append-system-prompt` to claude
	// when non-empty. Used by the Tasks feature (#145) to inject the Tasks
	// comment URL so In Progress runs have access to the task breakdown
	// without having to search for it.
	AppendSystemPrompt string

	// ContextDocsDir is the host path of the per-parent-issue context
	// document directory. Empty skips the sandbox ro-bind, leaving claude
	// reliant on the inline-injected issue bodies in the prompt.
	// Plumbed through to WorkSandboxConfig.ContextDocsDir (#261).
	ContextDocsDir string

	// DisableEditing routes a command-board mention (#346) into a discussion-
	// only mode by passing --disallowed-tools to claude. Editing tools
	// (Edit/Write/NotebookEdit) and write-side Bash patterns (git commit /
	// push, gh pr create/edit/merge/close) are blocked deterministically so
	// the model cannot make code changes or PRs even when the user
	// explicitly asks for it. Read-only tools (Read/Grep/Glob, gh issue
	// create/comment for issue triage) remain available.
	DisableEditing bool

	// DisableEditingParentIssue routes a parent-issue mention (#503) into
	// discussion-only mode via parentIssueDisallowedTools. Takes precedence
	// over DisableEditing when both are true.
	DisableEditingParentIssue bool

	// HeadroomBaseURL is the already-gated headroom proxy URL (#629). Empty →
	// no ANTHROPIC_BASE_URL injection → direct connection (current behavior).
	// The bot dispatchers do not set it per call; daemon stamps it via the
	// RunFunc returned by WithHeadroomRunFunc so every legacy RunBot turn picks
	// it up without touching each dispatcher.
	HeadroomBaseURL string

	// MainWorktreePath is the host path of the shared read-only main worktree
	// (`<workspaceDir>/<repo>/main`). When non-empty it is ro-bound inside the
	// sandbox so Claude can read the latest origin/main without write access
	// (#651). Empty delegates derivation to buildBwrapArgs (container + "main").
	MainWorktreePath string

	// PermissionMode selects the claude CLI permission flags (#624).
	// "" (empty) → --dangerously-skip-permissions (default, back-compat).
	// "auto" → --permission-mode auto.
	PermissionMode string
}

// RunFunc is the signature shared by RunBot and the dispatcher-injected
// closures (each bot dispatcher's runFn). Declaring it here lets daemon wrap
// RunBot with headroom gating (#629) in one place.
type RunFunc func(ctx context.Context, opts BotRunOptions) (BotRunResult, error)

// WithHeadroomRunFunc returns a RunFunc that stamps the gated HeadroomBaseURL
// (#629) onto every BotRunOptions before delegating to inner. A pre-set
// HeadroomBaseURL on opts is preserved (tests / explicit callers win). Passing
// a nil provider returns inner unchanged so the disabled path keeps the exact
// same RunBot reference.
func WithHeadroomRunFunc(h HeadroomProvider, inner RunFunc) RunFunc {
	if h == nil {
		return inner
	}
	return func(ctx context.Context, opts BotRunOptions) (BotRunResult, error) {
		if opts.HeadroomBaseURL == "" {
			opts.HeadroomBaseURL = HeadroomBaseURL(h)
		}
		return inner(ctx, opts)
	}
}

// noExitPlanModeSystemPrompt is injected as --append-system-prompt on every
// bot and pool turn (#435 案2). Claude's plan-first workflow (ExitPlanMode
// tool) treats the next user message as a plan approval/rejection; when the
// user responds with free text, Claude outputs "Plan was not approved" and
// stalls. This constant inhibits plan mode across all code paths.
const noExitPlanModeSystemPrompt = "plan-first ワークフロー（ExitPlanMode ツール）は使用禁止。実装可能なときは plan を挟まず直接実装に進め。ユーザーの返信を plan 承認待ち入力として解釈しないこと。"

// BuildAppendSystemPrompt returns the final --append-system-prompt value to
// pass to claude. The ExitPlanMode inhibitor (#435 案2) is always prepended;
// when base is non-empty it is appended after a blank line.
func BuildAppendSystemPrompt(base string) string {
	if base == "" {
		return noExitPlanModeSystemPrompt
	}
	return noExitPlanModeSystemPrompt + "\n\n" + base
}

// commandBoardDisallowedTools is the --disallowed-tools list applied when
// BotRunOptions.DisableEditing is true (#346 / #503 G4). The list blocks file
// edits, shell-escape patterns, and Bash patterns that turn a worktree into a
// commit / PR, while leaving read-only Bash and issue-triage gh subcommands
// available.
var commandBoardDisallowedTools = []string{
	"Edit",
	"Write",
	"NotebookEdit",
	// shell escape — `bash -c 'git push'` and friends (#503 G4)
	"Bash(bash:*)",
	"Bash(sh:*)",
	"Bash(zsh:*)",
	"Bash(env:*)",
	// git writes
	"Bash(git commit:*)",
	"Bash(git push:*)",
	"Bash(git tag:*)",
	"Bash(git rebase:*)",
	"Bash(git merge:*)",
	// PR writes
	"Bash(gh pr create:*)",
	"Bash(gh pr edit:*)",
	"Bash(gh pr merge:*)",
	"Bash(gh pr close:*)",
	"Bash(gh pr ready:*)",
	"Bash(gh pr review:*)",
	// release / actions / API bypass (#503 G4)
	"Bash(gh release:*)",
	"Bash(gh workflow run:*)",
	"Bash(gh api:*)",
}

// parentIssueDisallowedTools is the --disallowed-tools list applied when
// BotRunOptions.DisableEditingParentIssue is true (#503). Identical to
// commandBoardDisallowedTools — both modes block the same write surface —
// kept as a named constant so each mode's intent is self-documenting and the
// lists can diverge independently in the future.
var parentIssueDisallowedTools = commandBoardDisallowedTools

// disallowedToolsFor selects the --disallowed-tools list for a given run.
// Parent-issue mode (#503) takes precedence over command-board (#346) when
// both flags happen to be set.
func disallowedToolsFor(opts BotRunOptions) []string {
	if opts.DisableEditingParentIssue {
		return parentIssueDisallowedTools
	}
	if opts.DisableEditing {
		return commandBoardDisallowedTools
	}
	return nil
}

// appendDisallowedToolsArg returns args with --disallowed-tools appended when
// tools is non-empty. The list is joined with commas as the claude CLI expects.
func appendDisallowedToolsArg(args, tools []string) []string {
	if len(tools) == 0 {
		return args
	}
	return append(args, "--disallowed-tools", strings.Join(tools, ","))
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

// ErrClaudeAuth401 signals that claude reported HTTP 401 in its type=result
// event (is_error=true, api_error_status=401). This indicates a token refresh
// race: another concurrent claude process refreshed ~/.claude/.credentials.json
// and the in-memory token held by this process became invalid. The dispatcher
// recovers by sleeping 5 s then issuing claude --resume <session_id> so the
// new process re-reads the credentials file with the latest token.
var ErrClaudeAuth401 = errors.New("claude auth 401: token refresh race")

// ErrClaudeSessionLimit signals that the claude process reported a session
// context-length or turn-count limit in its type=result event (is_error=true,
// subtype=error_max_turns or matching result text). Claude did no useful work
// during this turn; the dispatcher must NOT count it toward the per-window
// quota. See #457 and parent #445.
var ErrClaudeSessionLimit = errors.New("claude session limit reached")

// isSessionLimitResponse reports whether raw is a claude result event that
// indicates the session hit its context-length or turn limit.
//
// Delegates to sessionlimit.IsResultSessionLimit which handles both:
//   - is_error=true: subtype="error_max_turns" or error text matching (#457)
//   - is_error=false: assistant text-only session limit notification (#515)
func isSessionLimitResponse(raw []byte) bool {
	return sessionlimit.IsResultSessionLimit(raw)
}

// isClaudeErrorResult reports whether raw is a claude result JSON with
// is_error=true. Used by runBotSimple to catch non-session-limit errors
// that parseBotJSONResponse would otherwise surface as valid replies.
func isClaudeErrorResult(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var env struct {
		IsError bool `json:"is_error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	return env.IsError
}

// RunBot executes one bot turn inside the bubblewrap sandbox and returns
// the assistant's plain-text reply.
//
// It reuses sandbox.go's buildBwrapArgs so the bot inherits the same mount
// policy (DL13: targeted binds, no bulk ~/.claude or ~/.ssh) without having
// to re-derive the filesystem layout. The session is persisted to
// ClaudeProjectsDir (rw-bound) so the next mention can `--resume` it.
//
// Streaming dispatch (#77):
//   - false → output-format json + wall-clock timeout(1) (short-read
//     workloads; Q&A and Issue Ops).
//   - true  → output-format stream-json + idle/tool_idle watchdog (long
//     Edit / Bash / make ci workloads that would otherwise be killed by
//     the 5-minute wall-clock; PR Ops).
func RunBot(ctx context.Context, opts BotRunOptions) (BotRunResult, error) {
	if err := validateBotOpts(opts); err != nil {
		return BotRunResult{}, err
	}
	// #76: every bot run drives the sandbox via the GitHub App's
	// installation token; Q&A's defense against runaway writes is the
	// author allowlist (#75), not a separate read-only PAT. An empty
	// token here means the dispatcher misfired — refuse the run so the
	// operator notices instead of silently shipping a sandbox with no
	// GitHub credentials.
	if opts.InstallationToken == "" {
		return BotRunResult{}, fmt.Errorf("bot run: streaming=%t requires an installation token; did the dispatcher fail to mint via InstallationTokenWithMinTTL?", opts.Streaming)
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

	// #79: start a per-run tinyproxy with AllowAll=true so HTTPS traffic
	// from the bot sandbox flows through a logged HTTP proxy. The access
	// log is mined later via ParseAllowedDomains to tighten the allow-list;
	// for now every CONNECT is forwarded so claude / curl / git keep
	// working while the operator builds a real allow-list from data.
	proxyLogPath := botProxyLogPath(opts.LogPath)
	pm, err := proxy.New(proxy.Options{LogPath: proxyLogPath, AllowAll: true, Kind: "bot", RunLogPath: opts.LogPath})
	if err != nil {
		return BotRunResult{}, fmt.Errorf("bot proxy: new: %w", err)
	}
	if err := pm.Start(ctx, proxy.AllowAllList()); err != nil {
		return BotRunResult{}, fmt.Errorf("bot proxy: start: %w", err)
	}
	defer pm.Stop()
	slog.InfoContext(ctx, "bot proxy started", "port", pm.Port(), "log", pm.LogPath())

	// #264: prefer the long-lived Fine-grained PAT for the sandbox's
	// GH_TOKEN when configured — see SelectSandboxGHToken for the rationale.
	sandboxGHToken := SelectSandboxGHToken(opts.Cfg, opts.InstallationToken)
	sbCfg := BuildWorkSandboxConfig(WorkSandboxInputs{
		Cfg:               opts.Cfg,
		Home:              opts.Home,
		WorktreePath:      opts.WorktreePath,
		SandboxGHToken:    sandboxGHToken,
		ProxyEnvVars:      pm.EnvVars(),
		HeadroomBaseURL:   opts.HeadroomBaseURL,
		ContextFile:       ctxFile,
		ClaudeProjectsDir: opts.ClaudeProjectsDir,
		ActionLogPath:     opts.ActionLogPath,
		NoActionFlagPath:  opts.NoActionFlagPath,
		EventsLogPath:     opts.EventsLogPath,
		GitAuthorName:     opts.GitAuthorName,
		GitAuthorEmail:    opts.GitAuthorEmail,
		ContextDocsDir:    opts.ContextDocsDir,
		MainWorktreePath:  opts.MainWorktreePath,
	})

	resolvedModel, err := resolveBotModel(opts.Cfg, opts.ModelAlias, opts.PoolPhase)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("resolve bot model: %w", err)
	}
	if _, err := fmt.Fprintf(logFile, "[bot] model_alias=%q pool_phase=%q resolved_model=%s streaming=%t\n", opts.ModelAlias, opts.PoolPhase, resolvedModel, opts.Streaming); err != nil {
		// Logging is best-effort; a write failure here must not abort the
		// run. The log file was just created above so this should never
		// realistically happen, but we guard anyway.
		_ = err
	}

	if opts.ResumeFallback {
		return runBotResumeStreaming(ctx, opts, logFile, sbCfg, resolvedModel)
	}
	if opts.Streaming {
		return runBotStreaming(ctx, opts, logFile, sbCfg, resolvedModel)
	}
	return runBotSimple(ctx, opts, logFile, sbCfg, resolvedModel)
}

// resolveBotModel picks the Claude model id RunBot will pass to `claude -p
// --model`. Precedence:
//
//  1. An explicit ModelAlias (the `:<suffix>` parsed from `@s:opus`) wins —
//     ResolveModel maps it through cfg.GetStringMap("bot.models").
//  2. Otherwise, when poolPhase is set (the #221 pool fallback closure passes
//     pool.Phase.String()), apply the phase alias via ResolvePoolPhaseModel.
//     This keeps a `@s` mention served via the fallback path on the same model
//     the pool itself would have used.
//  3. Otherwise fall through to ResolveModel(cfg, "") — the Sonnet default for
//     non-pool callers.
func resolveBotModel(cfg *config.Config, modelAlias, poolPhase string) (string, error) {
	if modelAlias == "" && poolPhase != "" {
		return ResolvePoolPhaseModel(cfg, poolPhase)
	}
	return ResolveModel(cfg, modelAlias), nil
}

// runBotSimple is the original Q&A / Issue Ops path: `claude -p
// --output-format json` wrapped in `timeout(1)`. Reply / usage are parsed
// from the single JSON envelope claude emits on stdout.
func runBotSimple(ctx context.Context, opts BotRunOptions, logFile *os.File, sbCfg WorkSandboxConfig, resolvedModel string) (BotRunResult, error) {
	bwrapArgs, err := buildBwrapArgs(sbCfg)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("build bwrap args: %w", err)
	}
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", opts.Timeout.Seconds()),
		"claude", "-p",
		// JSON output gives us the assistant text alongside `usage` token
		// counts so the bot's cost-cap guard (#21) can accumulate spend
		// per thread without spinning up the full stream-json watchdog.
		"--output-format", "json",
	)
	bwrapArgs = append(bwrapArgs, ClaudePermissionArgs(opts.PermissionMode)...)
	bwrapArgs = append(bwrapArgs,
		"--model", resolvedModel,
	)
	if opts.Resume {
		bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
	} else {
		bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
	}
	bwrapArgs = append(bwrapArgs, "--append-system-prompt", BuildAppendSystemPrompt(opts.AppendSystemPrompt))
	bwrapArgs = appendDisallowedToolsArg(bwrapArgs, disallowedToolsFor(opts))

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
	// 401 check before generic error handling: detect token refresh race.
	if is401Response(raw) {
		return res, fmt.Errorf("%w (session=%s)", ErrClaudeAuth401, opts.SessionID)
	}
	if exitCode == 124 {
		return res, fmt.Errorf("%w (timeout=%s)", ErrBotRunTimeout, opts.Timeout)
	}
	if runErr != nil {
		return res, fmt.Errorf("bot claude run: exit=%d: %w", exitCode, runErr)
	}
	// Detect is_error=true in the JSON result. parseBotJSONResponse returns
	// env.Result as the reply even when is_error=true, so a session-limit
	// response would reach the dispatcher as a non-empty "reply" without
	// this guard. Session limit turns must NOT count toward the quota (#457).
	if isSessionLimitResponse(raw) {
		return res, fmt.Errorf("%w", ErrClaudeSessionLimit)
	}
	if isClaudeErrorResult(raw) {
		return res, fmt.Errorf("bot claude run: claude reported error in output")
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
// claude_timeout (cfg.Runner().ClaudeTimeout) is retained as the outer
// timeout(1) hard cap so a stuck process cannot run forever even if the
// watchdog itself misbehaves.
//
// patternMonitor and countModifiedFiles are intentionally disabled here:
// the bot is given a discrete PR-Ops task with no exploration phase, and
// its worktree is the PR branch (modifications are expected), so neither
// signal carries the same meaning as in the coding flow.
func runBotStreaming(ctx context.Context, opts BotRunOptions, logFile *os.File, sbCfg WorkSandboxConfig, resolvedModel string) (BotRunResult, error) {
	runnerCfg := opts.Cfg.Runner()

	bwrapArgs, err := buildBwrapArgs(sbCfg)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("build bwrap args: %w", err)
	}
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", runnerCfg.ClaudeTimeout.Seconds()),
		"claude", "-p",
		"--output-format", "stream-json",
		"--verbose",                  // required by claude CLI when --print is combined with stream-json
		"--include-partial-messages", // SSE chunks keep lastActivity fresh during long assistant generation
	)
	bwrapArgs = append(bwrapArgs, ClaudePermissionArgs(opts.PermissionMode)...)
	bwrapArgs = append(bwrapArgs,
		"--model", resolvedModel,
	)
	if opts.Resume {
		bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
	} else {
		bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
	}
	bwrapArgs = append(bwrapArgs, "--append-system-prompt", BuildAppendSystemPrompt(opts.AppendSystemPrompt))
	bwrapArgs = appendDisallowedToolsArg(bwrapArgs, disallowedToolsFor(opts))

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
		debugPath:       debugPath,
		eventsJSONLPath: opts.EventsLogPath,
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
	// 401 check before generic error handling: detect token refresh race.
	if sres.claudeAuth401 {
		return res, fmt.Errorf("%w (session=%s)", ErrClaudeAuth401, sres.sessionID)
	}
	if runErr != nil {
		return res, fmt.Errorf("bot claude run: exit=%d: %w", exitCode, runErr)
	}
	// Session limit detection runs before the generic is_error check so that
	// is_error=false text-only responses (#515) are caught here too.
	if isSessionLimitResponse(sres.rawResponse) {
		return res, fmt.Errorf("%w", ErrClaudeSessionLimit)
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

// botProxyLogPath derives the bot proxy access-log path from the bot run
// log path. The bot dispatcher already places its log under
// ~/.config/symphony/logs/bot/<thread>-<ts>.log, so the proxy log lands
// next to it as <thread>-<ts>-proxy.log. Keeping the proxy log adjacent
// (rather than in a separate "proxy" subtree) means a single `ls` of the
// run's state surfaces both files together when post-mortem-ing a turn.
func botProxyLogPath(botLogPath string) string {
	ext := filepath.Ext(botLogPath)
	base := strings.TrimSuffix(botLogPath, ext)
	if ext == "" {
		ext = ".log"
	}
	return base + "-proxy" + ext
}

// is401Response returns true when raw is a claude stream-json or JSON-mode
// result event that carries HTTP 401 (is_error=true, api_error_status=401).
// Used by runBotSimple to surface ErrClaudeAuth401 from the JSON output path.
func is401Response(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var env struct {
		IsError        bool `json:"is_error"`
		APIErrorStatus int  `json:"api_error_status"`
	}
	return json.Unmarshal(raw, &env) == nil && env.IsError && env.APIErrorStatus == 401
}

// writeBotContextFile materialises the prompt as a temp file so it can be
// ro-bound into the sandbox via WorkSandboxConfig.ContextFile (which is a hard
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
