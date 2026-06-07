package symphony

import (
	"context"
	"errors"
	"log/slog"
)

// RuntimeRunner is implemented by any long-running per-project service.
// The interface exists to enable testing; production code uses *Poller.
type RuntimeRunner interface {
	Run(ctx context.Context) error
}

// ProjectRuntime bundles a per-project runner with its project metadata.
// It is the unit of lifecycle management for one GitHub Projects v2 project
// in multi-project daemon mode (S2). Per-project poller/bot inner
// implementations are extended in S3/S4; S2 establishes the goroutine
// structure only.
type ProjectRuntime struct {
	projectURL    string
	boardIssueURL string
	runner        RuntimeRunner
}

// NewProjectRuntime constructs a ProjectRuntime from the given project metadata
// and per-project runner. In production the runner is always a *Poller.
func NewProjectRuntime(projectURL, boardIssueURL string, runner RuntimeRunner) *ProjectRuntime {
	return &ProjectRuntime{
		projectURL:    projectURL,
		boardIssueURL: boardIssueURL,
		runner:        runner,
	}
}

// ProjectURL returns the project's URL for structured logging.
func (r *ProjectRuntime) ProjectURL() string { return r.projectURL }

// BoardIssueURL returns the board issue URL for structured logging.
func (r *ProjectRuntime) BoardIssueURL() string { return r.boardIssueURL }

// Run starts the per-project runner and blocks until ctx is cancelled or the
// runner returns an error. Context-cancellation errors indicate a clean shutdown
// and are not returned. Any other error is returned to the caller for logging;
// it does NOT cancel the shared context — other project runtimes continue running.
func (r *ProjectRuntime) Run(ctx context.Context) error {
	slog.InfoContext(ctx, "project runtime started",
		"event", "daemon.project_runtime.started",
		"project_url", r.projectURL,
		"board_issue_url", r.boardIssueURL,
	)
	err := r.runner.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		slog.ErrorContext(ctx, "project runtime stopped with error",
			"event", "daemon.project_runtime.error",
			"project_url", r.projectURL,
			"err", err,
		)
		return err
	}
	slog.InfoContext(ctx, "project runtime stopped",
		"event", "daemon.project_runtime.stopped",
		"project_url", r.projectURL,
	)
	return nil
}
