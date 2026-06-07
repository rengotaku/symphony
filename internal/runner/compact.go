package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"symphony/internal/config"
)

// ImplSessionStore persists and retrieves the impl-phase Claude session UUID
// for a given thread. Implementations live outside this package (typically a
// thin wrapper around bot.ThreadStore in cmd/daemon.go) to avoid a runner →
// bot import cycle.
//
// The impl runner generates a fresh UUID (--session-id, never --resume) for
// each impl run and writes it here before calling claude. The 401 retry loop
// can then reference it if res.sessionID is empty and claudeOpts.SessionID
// needs a fallback from persistent storage across daemon restarts.
type ImplSessionStore interface {
	UpsertImplSession(ctx context.Context, nameWithOwner string, issueNumber int, implSessionID string) error
}

// SessionLookup returns the persisted Claude session UUID a thread already
// holds, if any. The flow runner uses it to detect when a bot mention has
// already opened a conversation in the same worktree (#89: 1 issue = 1
// worktree) so that the flow run can `--resume` instead of starting a
// brand-new session and losing the Q&A history. A nil lookup, an empty
// returned UUID, or any error short-circuits the preflight — the runner
// proceeds with a fresh session and a normal `--session-id <uuid>`
// invocation.
//
// Implementations live outside this package (typically a thin wrapper
// around bot.ThreadStore in cmd/daemon.go) so the runner does not depend
// on bot — bot already imports runner, and the reverse direction would
// create an import cycle.
type SessionLookup interface {
	LookupSession(ctx context.Context, nameWithOwner string, issueNumber int) (sessionID string, err error)
}

// compactPreflight inspects the JSONL transcript Claude wrote for the
// existing session at worktreePath and, when the last recorded
// `usage.input_tokens` exceeds threshold, invokes
// `claude --resume <sid> -p /compact` inside the sandbox to summarize the
// conversation before the main flow run resumes it.
//
// Returns nil for every reason that should not block the flow: no session
// bound, transcript missing, transcript unparsable, threshold disabled
// (<= 0), or the /compact command itself failing — the run can still
// proceed with the un-compacted session. Hard failures bubble up only
// from the sandbox setup, which would also fail the main run.
//
// The function is intentionally a free function (not a Runner method) so
// the bot path can call into it in the future without depending on the
// flow Runner's fields.
func compactPreflight(
	ctx context.Context,
	runnerCfg config.RunnerConfig,
	home, worktreePath, sessionID string,
	sbCfg WorkSandboxConfig,
	permissionMode string,
) error {
	if sessionID == "" {
		return nil
	}
	if runnerCfg.CompactThresholdTokens <= 0 {
		return nil
	}
	tokens, ok, err := lastInputTokens(home, worktreePath, sessionID)
	if err != nil {
		slog.WarnContext(ctx, "compact preflight: failed to read session transcript; skipping",
			"session_id", sessionID, "worktree", worktreePath, "error", err)
		return nil
	}
	if !ok {
		slog.InfoContext(ctx, "compact preflight: no result event in transcript yet; skipping",
			"session_id", sessionID, "worktree", worktreePath)
		return nil
	}
	if tokens < runnerCfg.CompactThresholdTokens {
		slog.InfoContext(ctx, "compact preflight: under threshold",
			"input_tokens", tokens, "threshold", runnerCfg.CompactThresholdTokens)
		return nil
	}
	slog.InfoContext(ctx, "compact preflight: invoking /compact",
		"input_tokens", tokens, "threshold", runnerCfg.CompactThresholdTokens, "session_id", sessionID)
	return runCompact(ctx, runnerCfg, sessionID, sbCfg, permissionMode)
}

// lastInputTokens scans the session's JSONL transcript and returns the
// `usage.input_tokens` of the most recent assistant/result event. ok is
// false when the transcript exists but has no usage entry yet.
//
// Claude Code's transcript layout is a JSON-lines file at
// `<home>/.claude/projects/<encoded-cwd>/<sid>.jsonl`. Each line is one
// event; `usage` lives at the top of `result` events and at
// `message.usage` for assistant chunks. We accept either shape so we are
// robust to format drift between Claude Code versions.
func lastInputTokens(home, worktreePath, sessionID string) (tokens int64, ok bool, err error) {
	transcriptPath := transcriptFilePath(home, worktreePath, sessionID)
	f, err := os.Open(transcriptPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("open transcript %s: %w", transcriptPath, err)
	}
	defer func() { _ = f.Close() }()

	type usagePayload struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	}
	type transcriptLine struct {
		Type    string        `json:"type"`
		Usage   *usagePayload `json:"usage,omitempty"`
		Message *struct {
			Usage *usagePayload `json:"usage,omitempty"`
		} `json:"message,omitempty"`
	}

	var (
		last   int64
		hasAny bool
	)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, scannerBufSize), scannerBufSize)
	for scanner.Scan() {
		var line transcriptLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			continue
		}
		switch {
		case line.Usage != nil:
			last = totalInputTokens(line.Usage.InputTokens, line.Usage.CacheReadInputTokens, line.Usage.CacheCreationInputTokens)
			hasAny = true
		case line.Message != nil && line.Message.Usage != nil:
			last = totalInputTokens(line.Message.Usage.InputTokens, line.Message.Usage.CacheReadInputTokens, line.Message.Usage.CacheCreationInputTokens)
			hasAny = true
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, false, fmt.Errorf("scan transcript: %w", err)
	}
	return last, hasAny, nil
}

// totalInputTokens sums the input-side contributions Claude reports
// separately. /compact's job is to shrink everything that hits the prompt
// on the next turn, so cache-read and cache-creation slots count too.
func totalInputTokens(input, cacheRead, cacheCreate int64) int64 {
	return input + cacheRead + cacheCreate
}

// transcriptFilePath returns the absolute path of the JSONL file Claude
// writes for the given (worktreePath, sessionID) pair. Mirrors
// ClaudeProjectsDir's encoding (replace '/' AND '.' with '-'). See #114.
func transcriptFilePath(home, worktreePath, sessionID string) string {
	encoded := strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-")
	return filepath.Join(home, ".claude", "projects", encoded, sessionID+".jsonl")
}

// runCompact spawns `claude --resume <sid> -p /compact` inside the same
// bubblewrap sandbox the main run uses, so /compact's writes to the
// transcript stay confined to the ro/rw binds the flow already opened.
// The grace period is short — /compact is a single non-tool turn so it
// should never need the full ClaudeTimeout.
func runCompact(ctx context.Context, runnerCfg config.RunnerConfig, sessionID string, sbCfg WorkSandboxConfig, permissionMode string) error {
	bwrapArgs, err := buildBwrapArgs(sbCfg)
	if err != nil {
		slog.WarnContext(ctx, "compact preflight: build bwrap args failed; proceeding without compaction",
			"session_id", sessionID, "error", err)
		return nil
	}
	bwrapArgs = append(bwrapArgs, "--",
		"timeout", fmt.Sprintf("%.0f", compactTimeoutFor(runnerCfg).Seconds()),
		"claude", "-p", "/compact",
		"--resume", sessionID,
	)
	bwrapArgs = append(bwrapArgs, ClaudePermissionArgs(permissionMode)...)
	bwrapArgs = append(bwrapArgs,
		"--model", claudeModel,
	)
	cmd := exec.CommandContext(ctx, "bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		// Compact failure is best-effort: the main run can still proceed
		// with the un-compacted session. Log and continue.
		slog.WarnContext(ctx, "compact preflight: /compact invocation failed; proceeding without compaction",
			"session_id", sessionID, "error", runErr, "output", strings.TrimSpace(string(out)))
		return nil
	}
	return nil
}

// compactTimeoutFor returns the timeout for the /compact subprocess. We
// cap at 5 minutes so a hung /compact does not eat the main run's clock,
// and never exceed ClaudeTimeout for symmetry with the main run's outer
// bound.
func compactTimeoutFor(runnerCfg config.RunnerConfig) time.Duration {
	const maxCompact = 5 * time.Minute
	if runnerCfg.ClaudeTimeout < maxCompact {
		return runnerCfg.ClaudeTimeout
	}
	return maxCompact
}
