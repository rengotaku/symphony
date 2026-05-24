// Package ghclient wraps the `gh` CLI so every invocation is recorded in the
// github_api_calls table. A nil *Client falls back to plain exec without
// recording, ensuring backward-compatibility where no recorder is wired.
package ghclient

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// Recorder is the persistence interface for GitHub API call records.
// *metrics.Recorder implements this interface.
type Recorder interface {
	RecordGitHubAPICall(ctx context.Context, subcommand, endpoint, repo string, exitCode int, durationMs int64, calledAt time.Time) error
}

// Client wraps gh CLI execution and records each call via Recorder.
// A nil Client is valid and degrades to plain exec without recording.
type Client struct {
	rec Recorder
}

// New returns a Client that records calls via rec.
// rec may be nil — recording is then disabled.
func New(rec Recorder) *Client {
	return &Client{rec: rec}
}

// Output runs `gh <args>` and returns stdout. The call is recorded regardless
// of exit code. error is non-nil only when exec fails for reasons other than
// a non-zero exit (e.g. gh not found); non-zero exit is surfaced as *exec.ExitError.
func (c *Client) Output(ctx context.Context, args ...string) ([]byte, error) {
	calledAt := time.Now().UTC()
	cmd := exec.CommandContext(ctx, "gh", args...) //nolint:gosec // args are controlled by internal callers, not user input
	out, err := cmd.Output()
	exitCode, durationMs := exitInfo(err, calledAt)
	c.record(ctx, args, exitCode, durationMs, calledAt)
	return out, err
}

// Run runs `gh <args>` and discards output. The call is recorded regardless
// of exit code.
func (c *Client) Run(ctx context.Context, args ...string) error {
	calledAt := time.Now().UTC()
	cmd := exec.CommandContext(ctx, "gh", args...) //nolint:gosec // args are controlled by internal callers, not user input
	err := cmd.Run()
	exitCode, durationMs := exitInfo(err, calledAt)
	c.record(ctx, args, exitCode, durationMs, calledAt)
	return err
}

// CombinedOutput runs `gh <args>` and returns stdout+stderr combined. The call
// is recorded regardless of exit code.
func (c *Client) CombinedOutput(ctx context.Context, args ...string) ([]byte, error) {
	calledAt := time.Now().UTC()
	cmd := exec.CommandContext(ctx, "gh", args...) //nolint:gosec // args are controlled by internal callers, not user input
	out, err := cmd.CombinedOutput()
	exitCode, durationMs := exitInfo(err, calledAt)
	c.record(ctx, args, exitCode, durationMs, calledAt)
	return out, err
}

// exitInfo extracts the exit code and elapsed ms from a cmd error.
func exitInfo(err error, start time.Time) (exitCode int, durationMs int64) {
	durationMs = time.Since(start).Milliseconds()
	if err == nil {
		return 0, durationMs
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), durationMs
	}
	return 1, durationMs
}

// record sends the call metadata to the recorder (best-effort; errors are swallowed).
func (c *Client) record(ctx context.Context, args []string, exitCode int, durationMs int64, calledAt time.Time) {
	if c == nil || c.rec == nil {
		return
	}
	sub := extractSubcommand(args)
	ep, repo := extractEndpointAndRepo(args)
	_ = c.rec.RecordGitHubAPICall(ctx, sub, ep, repo, exitCode, durationMs, calledAt)
}

func extractSubcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if len(args) == 1 || strings.HasPrefix(args[1], "-") {
		return args[0]
	}
	return args[0] + " " + args[1]
}

func extractEndpointAndRepo(args []string) (endpoint, repo string) {
	for i, arg := range args {
		if arg == "--repo" && i+1 < len(args) {
			repo = args[i+1]
		}
	}
	// First positional arg at index 2 (after subcommand) that is not a flag.
	if len(args) > 2 && !strings.HasPrefix(args[2], "-") {
		endpoint = args[2]
		if repo == "" {
			repo = repoFromURL(endpoint)
		}
	}
	return endpoint, repo
}

func repoFromURL(u string) string {
	const prefix = "https://github.com/"
	if !strings.HasPrefix(u, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(u, prefix)
	parts := strings.SplitN(rest, "/", 4)
	if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
		return parts[0] + "/" + parts[1]
	}
	return ""
}
