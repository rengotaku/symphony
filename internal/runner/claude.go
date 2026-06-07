package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"symphony/internal/config"
	"symphony/internal/runner/ghclient"
)

// killCause represents the determined cause of claude process termination.
type killCause string

const (
	killCauseHeartbeat         killCause = "heartbeat_killed"
	killCauseTimeout           killCause = "timeout"
	killCauseRuntime           killCause = "runtime_error"
	killCauseRateLimitExceeded killCause = "rate_limit_exceeded"
	killCauseNoPR              killCause = "no_pr_created"
	killCauseClaudeAuth401     killCause = "claude_auth_401"
)

const (
	claudeModel    = "claude-sonnet-4-6"
	scannerBufSize = 1 << 20 // 1 MiB per line
)

// rateLimitAction describes how runClaude reacts to a rate_limit_event.
// Only status == "rejected" is treated as a real block; allowed / allowed_warning
// (and unknown statuses, as fail-safe) yield rateLimitActionNone.
type rateLimitAction int

const (
	rateLimitActionNone         rateLimitAction = iota // log/record only
	rateLimitActionWait                                // advance lastActivity to resetsAt
	rateLimitActionGracefulFail                        // kill and return failure
)

type claudeOutput struct {
	exitCode       int
	rawResponse    []byte          // stream-json の type=result イベント行（metrics.ParseUsage に渡す）
	cause          killCause       // 失敗時のみ非空
	rateLimitWaits []rateLimitWait // 検出された rate limit イベント（failure comment 用）
	modifiedFiles  int             // タイムアウト時点の git diff --stat ファイル数
	sessionID      string          // type=result event の session_id (401 resume retry 用)
}

// streamEvent is a single line from `claude -p --output-format stream-json`.
type streamEvent struct {
	Type           string         `json:"type"`
	IsError        bool           `json:"is_error"`
	APIErrorStatus int            `json:"api_error_status,omitempty"`
	SessionID      string         `json:"session_id,omitempty"`
	Message        *streamMessage `json:"message,omitempty"`
	RateLimitInfo  *rateLimitInfo `json:"rate_limit_info,omitempty"`
}

// streamMessage holds the assistant/user message payload of a stream-json line.
type streamMessage struct {
	Content []streamContentBlock `json:"content,omitempty"`
}

// streamContentBlock is one block inside an assistant/user message.
// For tool_use blocks, ID is the unique identifier; tool_result blocks reference
// the originating tool_use via ToolUseID.
type streamContentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	IsError   bool            `json:"is_error,omitempty"` // tool_result: true when bash exited non-zero
}

// rateLimitInfo holds the payload from a type=rate_limit_event stream line.
type rateLimitInfo struct {
	Status        string `json:"status"`
	ResetsAt      int64  `json:"resetsAt"`
	RateLimitType string `json:"rateLimitType"`
}

// rateLimitWait records a single rate_limit_event for inclusion in failure comments.
// Status is the rate_limit_info.status value (e.g. "allowed", "allowed_warning",
// "rejected"); it controls how the entry is rendered — only "rejected" is shown
// as actual blocking, others are informational notifications.
type rateLimitWait struct {
	DetectedAt    time.Time
	ResetsAt      time.Time
	RateLimitType string
	Status        string
	WaitSec       int
}

// claudeRunOptions configures optional behaviours on top of the fixed
// stream-json / sandbox pipeline. Zero values keep the pre-#89 behaviour
// (anonymous fresh session, no --session-id / --resume).
type claudeRunOptions struct {
	// SessionID, when non-empty, is passed as `--session-id` (first turn)
	// or `--resume` (subsequent turns) so the flow inherits the bot's
	// existing conversation in the same worktree (#89).
	SessionID string
	// Resume controls which flag accompanies SessionID: true = --resume,
	// false = --session-id. Callers determine which based on whether the
	// JSONL transcript at sessionID already exists.
	Resume bool
	// Model overrides the default claudeModel constant when non-empty. Used
	// by PhaseImpl to honour cfg.GetString("bot.model_impl") (#364).
	Model string
}

// runClaude executes claude -p inside a bwrap sandbox with stream-json output,
// tees each event line to logPath, and implements an idle-timeout watchdog.
// On heartbeat kill, process-tree/socket diagnostics are captured to debugPath.
//
// runnerCfg supplies all timeout/heartbeat thresholds (configurable via env or
// config.toml; see config.RunnerConfig). The previous compile-time defaults are
// reproduced when no overrides are set.
func runClaude(ctx context.Context, runnerCfg config.RunnerConfig, worktreePath, prompt, logPath, debugPath string, sbCfg WorkSandboxConfig, opts claudeRunOptions, rateLimitNotify func(string, time.Time)) (claudeOutput, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return claudeOutput{}, fmt.Errorf("mkdir log dir: %w", err)
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return claudeOutput{}, fmt.Errorf("create log file: %w", err)
	}
	defer func() { _ = logFile.Close() }()

	bwrapArgs, err := buildBwrapArgs(sbCfg)
	if err != nil {
		return claudeOutput{}, fmt.Errorf("build bwrap args: %w", err)
	}
	model := claudeModel
	if opts.Model != "" {
		model = opts.Model
	}
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", runnerCfg.ClaudeTimeout.Seconds()),
		"claude", "-p",
		"--output-format", "stream-json",
		"--verbose",                  // required by claude CLI when --print is combined with stream-json
		"--include-partial-messages", // emit SSE chunks as stream_event; keeps lastActivity fresh during long assistant message generation
	)
	bwrapArgs = append(bwrapArgs, ClaudePermissionArgs("")...) // coding flow: always bypassPermissions
	bwrapArgs = append(bwrapArgs,
		"--model", model,
	)
	if opts.SessionID != "" {
		if opts.Resume {
			bwrapArgs = append(bwrapArgs, "--resume", opts.SessionID)
		} else {
			bwrapArgs = append(bwrapArgs, "--session-id", opts.SessionID)
		}
	}

	cmd := exec.CommandContext(ctx, "bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Stderr = logFile

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return claudeOutput{}, fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return claudeOutput{}, fmt.Errorf("start bwrap: %w", err)
	}

	sres := runClaudeStreamingLoop(cmd, stdoutPipe, runnerCfg, logFile, streamingLoopOptions{
		debugPath:       debugPath,
		worktreePath:    worktreePath,
		pm:              newPatternMonitor(runnerCfg),
		eventsJSONLPath: sbCfg.EventsLogPath,
		rateLimitNotify: rateLimitNotify,
	})

	runErr := cmd.Wait()
	return finalizeClaudeRun(runErr, sres, runnerCfg, debugPath)
}

// streamingLoopOptions configures runClaudeStreamingLoop. All fields are
// optional; the zero value disables the corresponding feature.
//
// worktreePath enables `git diff --name-only` tracking in heartbeat events.
// PR Ops bot runs leave this empty: the bot's worktree is the PR branch
// (modifications are expected), so a non-zero modified count carries no
// "did claude do something" signal the way it does for the coding flow.
//
// pm enables explore-loop / no-code-change pattern detection. The bot path
// passes nil — it has no exploration concept (the model is given a discrete
// PR-Ops task), so the detector would either misfire or stay silent.
//
// debugPath is the path captureDiagnostics writes to on heartbeat kill.
// Empty disables diagnostic capture (used in unit tests; the bot leaves it
// non-empty to retain pstree/lsof/ss on watchdog kill).
//
// eventsJSONLPath is the host path of the Claude Code hook events JSONL file
// (e.g. <logBase>-events.jsonl). When non-empty, a tail goroutine watches for
// PreCompact / PostCompact hook events and updates compactGraceUntil so the
// watchdog does not kill during an autonomous /compact operation (#127).
type streamingLoopOptions struct {
	debugPath       string
	worktreePath    string
	pm              *patternMonitor
	eventsJSONLPath string
	// rateLimitNotify is called for every rate_limit_event observed in the
	// stream. status is "allowed", "allowed_warning", or "rejected";
	// resetAt is when the rate limit resets (may be zero). nil is a no-op.
	rateLimitNotify func(status string, resetAt time.Time)
}

// streamingLoopResult captures every signal the scanner+watchdog produced.
// finalizeClaudeRun combines it with cmd.Wait()'s exit status to return the
// caller-facing claudeOutput.
type streamingLoopResult struct {
	rawResponse       []byte
	isError           bool
	rateLimitWaits    []rateLimitWait
	modifiedFiles     int
	heartbeatKilled   bool
	rateLimitExceeded bool
	claudeAuth401     bool   // type=result had is_error=true && api_error_status=401
	sessionID         string // session_id from type=result event, for --resume retry
}

// runClaudeStreamingLoop reads stream-json events from stdoutPipe, tees them
// to logFile, runs the idle / tool_idle watchdog against cmd's process group,
// and handles rate_limit_event. The caller owns cmd construction (bwrap +
// claude args, Stdin, Stderr, --model, --session-id/--resume), Start()s the
// command before calling, and calls Wait() after this returns.
//
// Extracted from runClaude so the bot's PR Ops path (#58) can reuse the same
// watchdog / streaming policy without duplicating the body. Coding-only
// behaviour (countModifiedFiles + patternMonitor) is gated on opts so the
// bot path can opt out cleanly.
func runClaudeStreamingLoop(
	cmd *exec.Cmd,
	stdoutPipe io.Reader,
	runnerCfg config.RunnerConfig,
	logFile io.Writer,
	opts streamingLoopOptions,
) streamingLoopResult {
	var (
		mu                sync.Mutex
		lastActivity      = time.Now()
		heartbeatKilled   bool
		rateLimitExceeded bool
		inFlightTools     = make(map[string]struct{})
		lastModifiedCount int
		totalTools        int       // cumulative tool_use count (from stream-json assistant events)
		lastTool          string    // most recently seen tool name
		apiCalls          int       // cumulative message_start count (API call approximation)
		hasWrite          bool      // true once Edit/Write/MultiEdit has been called
		pushGraceUntil    time.Time // extended watchdog deadline after git push / gh pr create
		compactGraceUntil time.Time // extended watchdog deadline while /compact is running (#127)
	)

	// pendingBashCmds maps tool_use_id → bash command for Bash tool_use blocks.
	// Used to detect successful git push / gh pr create in the corresponding tool_result.
	// Accessed only in the scanner loop goroutine; no mutex required.
	pendingBashCmds := make(map[string]string)

	runStart := time.Now()

	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		ticker := time.NewTicker(runnerCfg.HeartbeatCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatchdog:
				return
			case <-ticker.C:
				elapsedMin := int(time.Since(runStart).Minutes())
				modified := 0
				if opts.worktreePath != "" {
					modified = countModifiedFiles(opts.worktreePath)
				}

				mu.Lock()
				lastModifiedCount = modified
				if modified > 0 {
					if now := time.Now(); now.After(lastActivity) {
						lastActivity = now
					}
				}
				hbTools := totalTools
				hbLastTool := lastTool
				hbAPI := apiCalls
				hbPhase := heartbeatPhase(totalTools, hasWrite, apiCalls)
				threshold := currentIdleThreshold(runnerCfg, len(inFlightTools))
				hbLastActivity := lastActivity
				hbGraceUntil := pushGraceUntil
				hbCompactGrace := compactGraceUntil
				mu.Unlock()

				now := time.Now()
				ciGrace := ""
				if hbGraceUntil.After(now) {
					ciGrace = hbGraceUntil.Format(time.RFC3339)
				}
				compactGraceStr := ""
				if hbCompactGrace.After(now) {
					compactGraceStr = hbCompactGrace.Format(time.RFC3339)
				}
				hb := heartbeatEvent{
					Ts:           now.UTC().Format(time.RFC3339),
					Kind:         "heartbeat",
					ElapsedMin:   elapsedMin,
					Modified:     modified,
					Tools:        hbTools,
					LastTool:     hbLastTool,
					API:          hbAPI,
					Phase:        hbPhase,
					CIGrace:      ciGrace,
					CompactGrace: compactGraceStr,
				}
				if hbJSON, err := json.Marshal(hb); err == nil {
					_, _ = fmt.Fprintf(logFile, "%s\n", hbJSON)
				}

				deadline := computeKillDeadline(hbLastActivity, threshold, hbGraceUntil, hbCompactGrace)
				if now.After(deadline) {
					mu.Lock()
					heartbeatKilled = true
					mu.Unlock()
					if opts.debugPath != "" && cmd.Process != nil {
						captureDiagnostics(cmd.Process.Pid, opts.debugPath)
					}
					killProcessGroup(cmd)
					return
				}
			}
		}
	}()

	// tail goroutine: watches events.jsonl for PreCompact / PostCompact hook
	// events and updates compactGraceUntil so the watchdog does not kill
	// during an autonomous /compact operation (#127). No-op when eventsJSONLPath
	// is empty (tests, bot runs that do not set EventsLogPath).
	stopTail := make(chan struct{})
	tailDone := make(chan struct{})
	go func() {
		defer close(tailDone)
		if opts.eventsJSONLPath != "" {
			tailEvents(stopTail, opts.eventsJSONLPath, &mu, &compactGraceUntil, logFile, runStart, runnerCfg)
		}
	}()

	var (
		rawResponse     []byte
		isError         bool
		claudeAuth401   bool
		resultSessionID string
		rateLimitWaits  []rateLimitWait
	)

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, scannerBufSize), scannerBufSize)
scanLoop:
	for scanner.Scan() {
		line := scanner.Bytes()

		mu.Lock()
		if now := time.Now(); now.After(lastActivity) {
			lastActivity = now
		}
		mu.Unlock()

		_, _ = fmt.Fprintf(logFile, "%s\n", line)

		var event streamEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		switch event.Type {
		case "result":
			isError = event.IsError
			rawResponse = bytes.Clone(line) // result event contains "usage" at top level
			if event.SessionID != "" {
				resultSessionID = event.SessionID
			}
			if event.IsError && event.APIErrorStatus == 401 {
				claudeAuth401 = true
			}
		case "message_start":
			mu.Lock()
			apiCalls++
			mu.Unlock()
		case "assistant", "user":
			added, removed := extractToolTransitions(&event)
			if len(added) > 0 || len(removed) > 0 {
				mu.Lock()
				for _, id := range added {
					inFlightTools[id] = struct{}{}
				}
				for _, id := range removed {
					delete(inFlightTools, id)
				}
				mu.Unlock()
			}
			if event.Type == "assistant" && event.Message != nil {
				for _, block := range event.Message.Content {
					if block.Type != "tool_use" {
						continue
					}
					mu.Lock()
					totalTools++
					lastTool = block.Name
					if isWriteTool(block.Name) {
						hasWrite = true
					}
					mu.Unlock()
					bashCmd := ""
					if block.Name == "Bash" {
						bashCmd = extractBashCommand(block.Input)
						if block.ID != "" {
							pendingBashCmds[block.ID] = bashCmd
						}
					}
					if opts.pm != nil {
						det := opts.pm.record(block.Name, bashCmd)
						if det.ExploreLoop {
							_, _ = fmt.Fprintf(logFile,
								"[pattern] 探索ループ検出: 直近%d件に探索系コマンドが%d件以上、Write/Edit=0\n",
								runnerCfg.PatternExploreWindow, runnerCfg.PatternExploreMinMatch)
						}
						if det.NoCodeChange {
							_, _ = fmt.Fprintf(logFile,
								"[pattern] コード変更なし探索検出: 直近%d件がすべてBashでWrite/Edit=0\n",
								runnerCfg.PatternExploreWindow)
						}
					}
				}
			}
			if event.Type == "user" && event.Message != nil {
				for _, c := range event.Message.Content {
					if c.Type != "tool_result" || c.ToolUseID == "" {
						continue
					}
					bashCmd, tracked := pendingBashCmds[c.ToolUseID]
					delete(pendingBashCmds, c.ToolUseID)
					if tracked && !c.IsError && isPushCommand(bashCmd) {
						grace := time.Now().Add(runnerCfg.CIPushGrace)
						// Cap grace at the hard ClaudeTimeout deadline so the watchdog
						// cannot be suppressed beyond the outer timeout(1) limit.
						if hardCap := runStart.Add(runnerCfg.ClaudeTimeout); grace.After(hardCap) {
							grace = hardCap
						}
						mu.Lock()
						if grace.After(pushGraceUntil) {
							pushGraceUntil = grace
						}
						mu.Unlock()
						_, _ = fmt.Fprintf(logFile,
							"[ci-grace] push detected, grace until %s\n",
							grace.Format(time.RFC3339))
					}
				}
			}
		case "rate_limit_event":
			if rl := event.RateLimitInfo; rl != nil {
				resetsAt := time.Unix(rl.ResetsAt, 0)
				waitSec := int(time.Until(resetsAt).Seconds())
				if waitSec < 0 {
					waitSec = 0
				}
				// Always log + record so allowed/allowed_warning events stay visible
				// in failure comments and metrics.
				_, _ = fmt.Fprintf(logFile,
					"[rate_limit] type=%s status=%s resetsAt=%s waitSec=%d\n",
					rl.RateLimitType, rl.Status, resetsAt.Format(time.RFC3339), waitSec)
				rateLimitWaits = append(rateLimitWaits, rateLimitWait{
					DetectedAt:    time.Now(),
					ResetsAt:      resetsAt,
					RateLimitType: rl.RateLimitType,
					Status:        rl.Status,
					WaitSec:       waitSec,
				})

				// Notify the shared rate-limit state so the poller can suppress
				// new dispatch. resetsAt is zero when the payload omits resetsAt.
				if opts.rateLimitNotify != nil {
					var notifyResetAt time.Time
					if rl.ResetsAt > 0 {
						notifyResetAt = resetsAt
					}
					opts.rateLimitNotify(rl.Status, notifyResetAt)
				}

				switch evaluateRateLimit(rl, time.Now(), runnerCfg.RateLimitMaxWait) {
				case rateLimitActionWait:
					// Suppress watchdog: idle clock will not advance until
					// resetsAt is reached.
					mu.Lock()
					if resetsAt.After(lastActivity) {
						lastActivity = resetsAt
					}
					mu.Unlock()
				case rateLimitActionGracefulFail:
					_, _ = fmt.Fprintf(logFile,
						"[rate_limit] wait %ds exceeds threshold %ds; graceful fail\n",
						waitSec, int(runnerCfg.RateLimitMaxWait.Seconds()))
					mu.Lock()
					rateLimitExceeded = true
					mu.Unlock()
					killProcessGroup(cmd)
					break scanLoop
				}
			}
		}
	}

	close(stopWatchdog)
	close(stopTail)
	<-watchdogDone
	<-tailDone

	mu.Lock()
	res := streamingLoopResult{
		rawResponse:       rawResponse,
		isError:           isError,
		rateLimitWaits:    rateLimitWaits,
		modifiedFiles:     lastModifiedCount,
		heartbeatKilled:   heartbeatKilled,
		rateLimitExceeded: rateLimitExceeded,
		claudeAuth401:     claudeAuth401,
		sessionID:         resultSessionID,
	}
	mu.Unlock()
	return res
}

// finalizeClaudeRun maps cmd.Wait() + streamingLoopResult onto the
// caller-facing claudeOutput. Shared between runClaude and the bot's PR Ops
// streaming path so kill-cause classification stays consistent.
func finalizeClaudeRun(runErr error, sres streamingLoopResult, runnerCfg config.RunnerConfig, debugPath string) (claudeOutput, error) {
	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	if sres.rateLimitExceeded {
		return claudeOutput{exitCode: 1, rawResponse: sres.rawResponse, cause: killCauseRateLimitExceeded, rateLimitWaits: sres.rateLimitWaits, modifiedFiles: sres.modifiedFiles},
			fmt.Errorf("%s (threshold=%ds)", killCauseRateLimitExceeded, int(runnerCfg.RateLimitMaxWait.Seconds()))
	}

	// 401 check before generic runtime_error: a stale in-memory OAuth token
	// produces is_error=true + api_error_status=401 in the type=result event.
	// Return killCauseClaudeAuth401 so the caller can --resume with fresh credentials.
	if sres.claudeAuth401 {
		return claudeOutput{exitCode: 1, rawResponse: sres.rawResponse, cause: killCauseClaudeAuth401, rateLimitWaits: sres.rateLimitWaits, modifiedFiles: sres.modifiedFiles, sessionID: sres.sessionID},
			fmt.Errorf("%s", killCauseClaudeAuth401)
	}

	if runErr != nil {
		cause := determineCause(runErr, sres.heartbeatKilled, sres.rateLimitExceeded)
		return claudeOutput{exitCode: exitCode, rawResponse: sres.rawResponse, cause: cause, rateLimitWaits: sres.rateLimitWaits, modifiedFiles: sres.modifiedFiles},
			fmt.Errorf("%s (exit=%d, debug=%s)", cause, exitCode, debugPath)
	}

	if sres.isError {
		return claudeOutput{exitCode: 1, rawResponse: sres.rawResponse, cause: killCauseRuntime, rateLimitWaits: sres.rateLimitWaits, modifiedFiles: sres.modifiedFiles},
			fmt.Errorf("claude reported error in output")
	}

	return claudeOutput{exitCode: 0, rawResponse: sres.rawResponse, rateLimitWaits: sres.rateLimitWaits, modifiedFiles: sres.modifiedFiles}, nil
}

// countModifiedFiles runs git diff --name-only in worktreePath and returns the number of
// modified tracked files. Returns 0 on error or when the worktree is clean.
func countModifiedFiles(worktreePath string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", worktreePath, "diff", "--name-only").Output()
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

// extractBashCommand extracts the "command" field from a Bash tool_use input block.
func extractBashCommand(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var m struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(input, &m); err != nil {
		return ""
	}
	return m.Command
}

// countClaudeProcesses returns the number of running processes named "claude"
// (best-effort; returns 0 on error or when none are found).
func countClaudeProcesses(ctx context.Context) int {
	out, err := exec.CommandContext(ctx, "pgrep", "-x", "claude").Output()
	if err != nil {
		return 0
	}
	return len(strings.Fields(string(out)))
}

// determineCause derives the kill cause from the wait error and runtime flags.
// rateLimitExceeded takes precedence over heartbeat / timeout because the
// graceful-fail path also kills the process via SIGTERM/SIGKILL and would
// otherwise be misclassified as heartbeat_killed.
// exitCode 124 is the standard exit code returned by timeout(1) when the command times out.
func determineCause(err error, heartbeatKilled, rateLimitExceeded bool) killCause {
	if rateLimitExceeded {
		return killCauseRateLimitExceeded
	}
	if ee, ok := err.(*exec.ExitError); ok {
		ws := ee.Sys().(syscall.WaitStatus)
		if heartbeatKilled && ws.Signaled() {
			return killCauseHeartbeat
		}
		if ee.ExitCode() == 124 {
			return killCauseTimeout
		}
	}
	return killCauseRuntime
}

// extractToolTransitions returns tool_use IDs to add (from assistant events)
// and tool_use_id values to remove (from user events with tool_result blocks).
// Both slices are nil when the event has no tracked transitions, so callers can
// short-circuit without acquiring the watchdog lock.
func extractToolTransitions(event *streamEvent) (added, removed []string) {
	if event == nil || event.Message == nil {
		return nil, nil
	}
	switch event.Type {
	case "assistant":
		for _, c := range event.Message.Content {
			if c.Type == "tool_use" && c.ID != "" {
				added = append(added, c.ID)
			}
		}
	case "user":
		for _, c := range event.Message.Content {
			if c.Type == "tool_result" && c.ToolUseID != "" {
				removed = append(removed, c.ToolUseID)
			}
		}
	}
	return added, removed
}

// currentIdleThreshold returns the watchdog idle threshold given the number of
// tool_use events currently in flight. While at least one tool is running,
// claude CLI emits no progress events between tool_use and tool_result, so the
// relaxed ToolIdleTimeout applies; otherwise the default IdleTimeout is used.
func currentIdleThreshold(runnerCfg config.RunnerConfig, inFlight int) time.Duration {
	if inFlight > 0 {
		return runnerCfg.ToolIdleTimeout
	}
	return runnerCfg.IdleTimeout
}

// evaluateRateLimit decides how runClaude should react to a rate_limit_event.
// Only "rejected" status is treated as a real block; "allowed" / "allowed_warning"
// (and any unknown status, as fail-safe) yield rateLimitActionNone so the
// watchdog stays armed against genuine hangs.
func evaluateRateLimit(rl *rateLimitInfo, now time.Time, maxWait time.Duration) rateLimitAction {
	if rl == nil || rl.Status != "rejected" {
		return rateLimitActionNone
	}
	waitDur := time.Unix(rl.ResetsAt, 0).Sub(now)
	if waitDur > maxWait {
		return rateLimitActionGracefulFail
	}
	return rateLimitActionWait
}

// killProcessGroupGrace is the wait between SIGTERM and SIGKILL in
// killProcessGroup. Production keeps the original 3s; watchdog unit tests
// override it via a t.Cleanup to keep test wall-clock bounded.
var killProcessGroupGrace = 3 * time.Second

// killProcessGroup terminates cmd's process group with SIGTERM, sleeps briefly
// to let children exit cleanly, then SIGKILLs anything still running. Falls
// back to signaling the parent process directly if pgid lookup fails.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		time.Sleep(killProcessGroupGrace)
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(killProcessGroupGrace)
	_ = cmd.Process.Kill()
}

// captureDiagnostics saves pstree / lsof / ss output for pid to debugPath.
func captureDiagnostics(pid int, debugPath string) {
	if err := os.MkdirAll(filepath.Dir(debugPath), 0o700); err != nil {
		return
	}

	pidStr := strconv.Itoa(pid)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "=== Diagnostics at %s (bwrap pid=%d) ===\n\n", time.Now().Format(time.RFC3339), pid)

	runDiag := func(header, name string, args ...string) {
		fmt.Fprintf(&buf, "=== %s ===\n", header)
		diagCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(diagCtx, name, args...).CombinedOutput()
		if err != nil {
			fmt.Fprintf(&buf, "error: %v\n", err)
		}
		buf.Write(out)
		buf.WriteByte('\n')
	}

	runDiag("pstree -p -l "+pidStr, "pstree", "-p", "-l", pidStr)
	runDiag("lsof -p "+pidStr+" -n", "lsof", "-p", pidStr, "-n")
	runDiag("ss -tunap", "ss", "-tunap")

	_ = os.WriteFile(debugPath, buf.Bytes(), 0o600)
}

// findPRURL returns the URL of the first open PR with head == currentBranch, or "" if none.
func findPRURL(ctx context.Context, gh *ghclient.Client, repoNameWithOwner, worktreePath string) (string, error) {
	branch, err := currentBranch(ctx, worktreePath)
	if err != nil || branch == "" {
		return "", err
	}

	args := []string{
		"pr", "list",
		"--repo", repoNameWithOwner,
		"--head", branch,
		"--json", "url",
		"--limit", "1",
	}
	var out []byte
	if gh != nil {
		out, err = gh.Output(ctx, args...)
	} else {
		out, err = exec.CommandContext(ctx, "gh", args...).Output()
	}
	if err != nil {
		return "", nil // gh failure is non-fatal; we just have no PR URL
	}

	var prs []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(out, &prs); err != nil || len(prs) == 0 {
		return "", nil
	}
	return prs[0].URL, nil
}

// parseOpenIssuePRs parses the JSON produced by `gh pr list --json url,headRefName`
// and returns the URL and branch of the first entry whose head branch starts
// with prefix. Returns ("", "") when no match is found or the JSON is malformed.
// Kept as a separate pure function so tests can drive it without a real gh binary.
func parseOpenIssuePRs(out []byte, prefix string) (prURL, branch string) {
	var prs []struct {
		URL         string `json:"url"`
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return "", ""
	}
	for _, pr := range prs {
		if strings.HasPrefix(pr.HeadRefName, prefix) {
			return pr.URL, pr.HeadRefName
		}
	}
	return "", ""
}

// findOpenIssuePRs returns the URL and branch of the first open PR whose head
// branch matches the feat/issue-<N>-* naming convention, or ("", "") when none
// exist. Errors from gh are treated as non-fatal so the caller can fall back to
// the normal worktree-create path (#493).
func findOpenIssuePRs(ctx context.Context, gh *ghclient.Client, repoNameWithOwner string, issueNumber int) (prURL, branch string) {
	args := []string{
		"pr", "list",
		"--repo", repoNameWithOwner,
		"--state", "open",
		"--json", "url,headRefName",
		"--limit", "100",
	}
	var (
		out []byte
		err error
	)
	if gh != nil {
		out, err = gh.Output(ctx, args...)
	} else {
		out, err = exec.CommandContext(ctx, "gh", args...).Output() //nolint:gosec // args are statically constructed in lookupOpenPRForIssue, no user input
	}
	if err != nil {
		return "", ""
	}
	return parseOpenIssuePRs(out, fmt.Sprintf("feat/issue-%d-", issueNumber))
}

// parsePRNumberFromURL extracts the PR number from a GitHub PR URL such
// as `https://github.com/owner/repo/pull/123`. Returns 0 when the URL is
// empty or malformed so callers can treat "no number" the same as "no
// URL" without inspecting an error.
func parsePRNumberFromURL(prURL string) int {
	if prURL == "" {
		return 0
	}
	const marker = "/pull/"
	idx := strings.LastIndex(prURL, marker)
	if idx < 0 {
		return 0
	}
	tail := prURL[idx+len(marker):]
	// Trim any trailing path (`/files`) or query string so the parse
	// works on the canonical PR URL and the `gh pr view --json url`
	// payload alike.
	if cut := strings.IndexAny(tail, "/?#"); cut >= 0 {
		tail = tail[:cut]
	}
	n, err := strconv.Atoi(tail)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// validatePRBase returns an error if the PR's base branch is not "main".
func validatePRBase(ctx context.Context, gh *ghclient.Client, prURL string) error {
	args := []string{"pr", "view", prURL, "--json", "baseRefName"}
	var (
		out []byte
		err error
	)
	if gh != nil {
		out, err = gh.Output(ctx, args...)
	} else {
		out, err = exec.CommandContext(ctx, "gh", args...).Output()
	}
	if err != nil {
		return fmt.Errorf("gh pr view: %w", err)
	}
	var pr struct {
		BaseRefName string `json:"baseRefName"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return fmt.Errorf("parse pr json: %w", err)
	}
	if pr.BaseRefName != "main" {
		return fmt.Errorf("PR base is %q, must be main (DL18)", pr.BaseRefName)
	}
	return nil
}

// closePR closes a PR by URL (best-effort, ignores errors).
func closePR(ctx context.Context, gh *ghclient.Client, prURL string) {
	args := []string{"pr", "close", prURL, "--delete-branch=false"}
	if gh != nil {
		_ = gh.Run(ctx, args...)
	} else {
		_ = exec.CommandContext(ctx, "gh", args...).Run()
	}
}

// prClosesIssue returns true if the PR has at least one closingIssuesReferences entry.
// Returns true on API error (fail-open) so a transient gh failure does not block the run.
func prClosesIssue(ctx context.Context, gh *ghclient.Client, prURL string) bool {
	args := []string{"pr", "view", prURL, "--json", "closingIssuesReferences"}
	var (
		out []byte
		err error
	)
	if gh != nil {
		out, err = gh.Output(ctx, args...)
	} else {
		out, err = exec.CommandContext(ctx, "gh", args...).Output()
	}
	if err != nil {
		return true // fail-open: assume linked if we cannot check
	}
	var pr struct {
		ClosingIssuesReferences []struct {
			Number int `json:"number"`
		} `json:"closingIssuesReferences"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return true // fail-open
	}
	return len(pr.ClosingIssuesReferences) > 0
}

// linkPRToIssue appends `Closes #<issueNumber>` to the PR body via `gh pr edit`
// so GitHub registers the development link. Returns the issue number that was
// linked, or an error if the bot lacks edit permission or the gh call fails.
//
// Idempotent: if the PR body already contains `Closes #<issueNumber>`
// (case-insensitive, allowing `closes`/`fixes`/`resolves`), it is treated as a
// no-op and the issue number is returned without invoking `gh pr edit`.
func linkPRToIssue(ctx context.Context, gh *ghclient.Client, prURL string, issueNumber int) (int, error) {
	body, err := fetchPRBody(ctx, gh, prURL)
	if err != nil {
		return 0, fmt.Errorf("fetch PR body: %w", err)
	}
	if prBodyClosesIssue(body, issueNumber) {
		return issueNumber, nil
	}
	newBody := appendClosesLine(body, issueNumber)
	if err := editPRBody(ctx, gh, prURL, newBody); err != nil {
		return 0, fmt.Errorf("edit PR body: %w", err)
	}
	return issueNumber, nil
}

// fetchPRBody returns the current PR body via `gh pr view --json body`.
func fetchPRBody(ctx context.Context, gh *ghclient.Client, prURL string) (string, error) {
	args := []string{"pr", "view", prURL, "--json", "body"}
	var (
		out []byte
		err error
	)
	if gh != nil {
		out, err = gh.Output(ctx, args...)
	} else {
		out, err = exec.CommandContext(ctx, "gh", args...).Output()
	}
	if err != nil {
		return "", err
	}
	var pr struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return "", err
	}
	return pr.Body, nil
}

// editPRBody updates the PR body via `gh pr edit <url> --body <new>`.
func editPRBody(ctx context.Context, gh *ghclient.Client, prURL, body string) error {
	args := []string{"pr", "edit", prURL, "--body", body}
	var (
		out []byte
		err error
	)
	if gh != nil {
		out, err = gh.CombinedOutput(ctx, args...)
	} else {
		cmd := exec.CommandContext(ctx, "gh", args...)
		out, err = cmd.CombinedOutput()
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// closesRefPattern matches GitHub's recognized closing-issue keywords followed
// by `#<n>`. Keywords: close[s|d], fix[es|ed], resolve[s|d]. Case-insensitive.
var closesRefPattern = regexp.MustCompile(`(?i)\b(?:clos(?:e[sd]?|ing)|fix(?:e[sd]?|ing)?|resolv(?:e[sd]?|ing))\s+#(\d+)`)

// prBodyClosesIssue reports whether body already contains a closing reference
// for the given issue number (e.g. `Closes #42`).
func prBodyClosesIssue(body string, issueNumber int) bool {
	for _, m := range closesRefPattern.FindAllStringSubmatch(body, -1) {
		if len(m) < 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err == nil && n == issueNumber {
			return true
		}
	}
	return false
}

// appendClosesLine returns body with `\n\nCloses #<issueNumber>` appended,
// trimming only trailing whitespace so the existing body is preserved verbatim.
func appendClosesLine(body string, issueNumber int) string {
	trimmed := strings.TrimRight(body, " \t\r\n")
	suffix := fmt.Sprintf("Closes #%d", issueNumber)
	if trimmed == "" {
		return suffix
	}
	return trimmed + "\n\nCloses #" + strconv.Itoa(issueNumber)
}

func currentBranch(ctx context.Context, worktreePath string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", worktreePath,
		"rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// heartbeatEvent is the JSON Lines record written to the log on each watchdog tick.
type heartbeatEvent struct {
	Ts           string `json:"ts"`
	Kind         string `json:"kind"`
	ElapsedMin   int    `json:"elapsed_min"`
	Modified     int    `json:"modified"`
	Tools        int    `json:"tools"`
	LastTool     string `json:"last_tool,omitempty"`
	API          int    `json:"api"`
	Phase        string `json:"phase"`
	CIGrace      string `json:"ci_grace,omitempty"`      // RFC3339 when push grace is active
	CompactGrace string `json:"compact_grace,omitempty"` // RFC3339 when compact grace is active (#127)
}

// heartbeatPhase returns the current execution phase based on cumulative counters.
// Phase precedence: writing > reading > thinking > idle.
func heartbeatPhase(totalTools int, hasWrite bool, apiCalls int) string {
	switch {
	case hasWrite:
		return "writing"
	case totalTools > 0:
		return "reading"
	case apiCalls > 0:
		return "thinking"
	default:
		return "idle"
	}
}

// computeKillDeadline returns the time at which the watchdog should kill claude.
// It is the latest of:
//   - lastActivity + threshold (normal idle deadline)
//   - any grace time in graces (e.g. pushGraceUntil, compactGraceUntil)
func computeKillDeadline(lastActivity time.Time, threshold time.Duration, graces ...time.Time) time.Time {
	deadline := lastActivity.Add(threshold)
	for _, g := range graces {
		if g.After(deadline) {
			deadline = g
		}
	}
	return deadline
}

// isPushCommand returns true when cmd is a git push or gh pr create invocation
// that could trigger CI, warranting a watchdog grace period.
func isPushCommand(cmd string) bool {
	return strings.Contains(cmd, "git push") || strings.Contains(cmd, "gh pr create")
}

// isWriteTool returns true for tools that modify files.
func isWriteTool(name string) bool {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	default:
		return false
	}
}

// hooksEvent is the minimal shape of a JSON line from <runID>-events.jsonl
// that carries Claude Code hook events. Only the "hook" field is read here;
// data contents are intentionally not logged to avoid leaking secrets.
type hooksEvent struct {
	Hook string `json:"hook"`
}

// tailEvents reads new lines from eventsPath and updates compactGraceUntil
// when PreCompact / PostCompact hook events are detected. It returns when stop
// is closed. The function is safe to call with an empty eventsPath — it returns
// immediately, making it a no-op when the caller does not set eventsJSONLPath.
//
// File-not-found is tolerated for up to 30 s (the file is pre-created in
// production but may lag in test environments). After 30 s a single warn log
// is emitted and the function returns, disabling compact detection for this run
// without affecting the main watchdog.
func tailEvents(
	stop <-chan struct{},
	eventsPath string,
	mu *sync.Mutex,
	compactGraceUntil *time.Time,
	logFile io.Writer,
	runStart time.Time,
	runnerCfg config.RunnerConfig,
) {
	if eventsPath == "" {
		return
	}

	hardCap := runStart.Add(runnerCfg.ClaudeTimeout)
	openDeadline := time.Now().Add(30 * time.Second)

	var f *os.File
	for f == nil {
		var err error
		f, err = os.Open(eventsPath)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			_, _ = fmt.Fprintf(logFile, "[compact-grace] events.jsonl open error: %v\n", err)
			return
		}
		if time.Now().After(openDeadline) {
			_, _ = fmt.Fprintf(logFile, "[compact-grace] events.jsonl not found after 30s, compact detection disabled\n")
			return
		}
		select {
		case <-stop:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer func() { _ = f.Close() }()

	reader := bufio.NewReader(f)
	var partial []byte
	pollTicker := time.NewTicker(100 * time.Millisecond)
	defer pollTicker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-pollTicker.C:
			for {
				data, err := reader.ReadBytes('\n')
				if len(data) > 0 {
					if data[len(data)-1] == '\n' {
						full := append(partial, data[:len(data)-1]...) //nolint:gocritic
						partial = nil
						processCompactHookLine(full, mu, compactGraceUntil, logFile, hardCap, runnerCfg)
					} else {
						partial = append(partial, data...)
					}
				}
				if err != nil {
					break // EOF or real error — wait for next poll
				}
			}
		}
	}
}

// processCompactHookLine parses a single events.jsonl line and updates
// compactGraceUntil based on the hook type. Only "hook" field is inspected;
// the data payload is not logged (secrets guard, DL from issue #127).
func processCompactHookLine(
	line []byte,
	mu *sync.Mutex,
	compactGraceUntil *time.Time,
	logFile io.Writer,
	hardCap time.Time,
	runnerCfg config.RunnerConfig,
) {
	if len(line) == 0 {
		return
	}
	var ev hooksEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	switch ev.Hook {
	case "PreCompact":
		grace := time.Now().Add(runnerCfg.CompactGrace)
		if grace.After(hardCap) {
			grace = hardCap
		}
		mu.Lock()
		if grace.After(*compactGraceUntil) {
			*compactGraceUntil = grace
		}
		mu.Unlock()
		_, _ = fmt.Fprintf(logFile, "[compact-grace] PreCompact detected, grace until %s\n",
			grace.Format(time.RFC3339))
	case "PostCompact", "Stop":
		mu.Lock()
		*compactGraceUntil = time.Now()
		mu.Unlock()
		_, _ = fmt.Fprintf(logFile, "[compact-grace] %s detected, grace expired\n", ev.Hook)
	}
}
