package runner

import (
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
)

// sessionJSONLExists reports whether the claude transcript at
// <claudeProjectsDir>/<sessionID>.jsonl has any persisted content. RunBotResume
// uses this to decide between `--resume` (file exists) and `--session-id`
// (file missing → fresh session). The zero-byte case is treated as "no
// transcript" because PoC #233 observed that --resume against an empty jsonl
// fails the same way as --resume against a non-existent path.
func sessionJSONLExists(claudeProjectsDir, sessionID string) bool {
	if claudeProjectsDir == "" || sessionID == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(claudeProjectsDir, sessionID+".jsonl"))
	return err == nil && info.Size() > 0
}

// writeStreamJSONUserMessage emits one newline-terminated stream-json user
// message to w and then closes w so claude sees stdin EOF and exits with
// code 0 after processing pending turns (the --resume auto-inject and our
// prompt). PoC #233 confirmed stdin EOF is not a kill — claude finishes the
// in-flight turn and exits cleanly.
//
// Close is attempted even when Write fails so a half-open pipe does not
// leak; the returned error is the first error encountered.
func writeStreamJSONUserMessage(w io.WriteCloser, content string) error {
	msg := struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}{Type: "user"}
	msg.Message.Role = "user"
	msg.Message.Content = content

	data, err := json.Marshal(msg)
	if err != nil {
		_ = w.Close()
		return fmt.Errorf("marshal user message: %w", err)
	}
	data = append(data, '\n')

	if _, werr := w.Write(data); werr != nil {
		_ = w.Close()
		return fmt.Errorf("write user message: %w", werr)
	}
	return w.Close()
}

// runBotResumeStreaming is the on-demand fallback path used when a pool
// process dies mid-mention (#221) and the dispatcher needs to re-issue the
// mention against an existing session transcript.
//
// Differences from runBotStreaming:
//   - `--input-format stream-json`: stdin is a newline-delimited stream of
//     user-message JSON instead of a raw prompt string. This is required to
//     send a second user turn after claude's --resume auto-inject turn.
//   - jsonl existence determines `--resume` vs `--session-id`: PoC #233
//     showed --resume on a missing transcript fails, so we fall back to a
//     fresh session here rather than burdening every caller with the check.
//   - The mention prompt is written as a single user JSON message; stdin is
//     then closed so claude processes the auto-inject ("Continue from where
//     you left off." → "No response requested.") plus our prompt, emits two
//     result events, and exits with code 0.
//
// The streaming loop already captures the LAST result event into rawResponse
// (each `result` line clones over the previous), so the auto-inject response
// is naturally discarded and the mention's actual response is what surfaces
// to parseBotJSONResponse. The "auto-inject does not leak to caller"
// guarantee is anchored to that loop contract — see the streaming-loop
// test added in the same change.
func runBotResumeStreaming(ctx context.Context, opts BotRunOptions, logFile *os.File, sbCfg WorkSandboxConfig, resolvedModel string) (BotRunResult, error) {
	runnerCfg := opts.Cfg.Runner()

	bwrapArgs, err := buildBwrapArgs(sbCfg)
	if err != nil {
		return BotRunResult{}, fmt.Errorf("build bwrap args: %w", err)
	}
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", runnerCfg.ClaudeTimeout.Seconds()),
		"claude", "-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	)
	bwrapArgs = append(bwrapArgs, ClaudePermissionArgs(opts.PermissionMode)...)
	bwrapArgs = append(bwrapArgs,
		"--model", resolvedModel,
	)

	// PoC #233: --resume against a missing/empty jsonl fails. Fall back to
	// --session-id so the caller can treat fallback as idempotent regardless
	// of how far the pool got before dying.
	resume := sessionJSONLExists(opts.ClaudeProjectsDir, opts.SessionID)
	if resume {
		bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
	} else {
		bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
		_, _ = fmt.Fprintf(logFile,
			"[bot-resume] session jsonl missing or empty, falling back to fresh --session-id %s\n",
			opts.SessionID)
	}
	bwrapArgs = append(bwrapArgs, "--append-system-prompt", BuildAppendSystemPrompt(opts.AppendSystemPrompt))
	bwrapArgs = appendDisallowedToolsArg(bwrapArgs, disallowedToolsFor(opts))

	cmd := exec.CommandContext(ctx, "bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = logFile

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return BotRunResult{}, fmt.Errorf("bot resume run: stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return BotRunResult{}, fmt.Errorf("bot resume run: stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		return BotRunResult{}, fmt.Errorf("bot resume run: start bwrap: %w", err)
	}

	if werr := writeStreamJSONUserMessage(stdinPipe, opts.Prompt); werr != nil {
		// Don't bail: claude may still emit a result event before failing,
		// and the streaming loop's watchdog will eventually time out if not.
		// Log and let the loop drain.
		_, _ = fmt.Fprintf(logFile, "[bot-resume] stdin write: %v\n", werr)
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

	// Strip the auto-inject sentinel if it somehow lands in rawResponse: the
	// streaming loop's last-result-wins behavior already discards it, but
	// guard the surface in case CLI semantics shift. The sentinel reply is
	// short and stable per PoC #233.
	reply, in, out := parseBotJSONResponse(sres.rawResponse)
	if strings.TrimSpace(reply) == autoInjectAssistantReply {
		_, _ = fmt.Fprintf(logFile,
			"[bot-resume] last result was auto-inject sentinel %q; treating as empty reply\n",
			autoInjectAssistantReply)
		reply = ""
	}

	res := BotRunResult{
		Reply:        reply,
		ExitCode:     exitCode,
		RawResult:    sres.rawResponse,
		InputTokens:  in,
		OutputTokens: out,
	}
	if opts.NoActionFlagPath != "" {
		if data, readErr := os.ReadFile(opts.NoActionFlagPath); readErr == nil {
			res.NoAction = strings.TrimSpace(string(data)) != ""
		}
	}

	if sres.heartbeatKilled {
		return res, fmt.Errorf("%w (idle_timeout=%s tool_idle_timeout=%s)",
			ErrBotRunTimeout, runnerCfg.IdleTimeout, runnerCfg.ToolIdleTimeout)
	}
	if exitCode == 124 {
		return res, fmt.Errorf("%w (claude_timeout=%s)", ErrBotRunTimeout, runnerCfg.ClaudeTimeout)
	}
	if sres.rateLimitExceeded {
		return res, fmt.Errorf("bot resume run: rate limit exceeded (threshold=%s)", runnerCfg.RateLimitMaxWait)
	}
	if sres.claudeAuth401 {
		return res, fmt.Errorf("%w (session=%s)", ErrClaudeAuth401, sres.sessionID)
	}
	if runErr != nil {
		return res, fmt.Errorf("bot resume run: exit=%d: %w", exitCode, runErr)
	}
	// Session limit detection runs before the generic is_error check so that
	// is_error=false text-only responses (#515) are caught here too.
	if isSessionLimitResponse(sres.rawResponse) {
		return res, fmt.Errorf("%w", ErrClaudeSessionLimit)
	}
	if sres.isError {
		return res, fmt.Errorf("bot resume run: claude reported error in output")
	}
	if res.Reply == "" {
		if opts.NoActionFlagPath == "" {
			return res, fmt.Errorf("bot resume run: empty reply (exit=%d)", exitCode)
		}
		if res.NoAction {
			return res, fmt.Errorf("%w (exit=%d)", ErrBotRunNoAction, exitCode)
		}
	}
	return res, nil
}

// autoInjectAssistantReply is the assistant text claude produces in response
// to its own `--resume` auto-injected "Continue from where you left off."
// turn (PoC #233). The streaming loop's last-result-wins behavior is the
// primary mechanism that hides this from callers; this constant powers a
// belt-and-suspenders check in runBotResumeStreaming for the edge case where
// the mention's actual response is somehow skipped.
const autoInjectAssistantReply = "No response requested."
