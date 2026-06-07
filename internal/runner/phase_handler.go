package runner

import (
	"context"
	"time"

	"symphony/internal/projects"
)

// phaseHandler abstracts phase-specific branching inside Runner.Run() so the
// Run body contains no if-on-phase blocks. Each Phase value maps to exactly
// one concrete handler (implHandler / qaHandler).
type phaseHandler interface {
	// OnStart returns a defer-ready cleanup func. PhaseImpl uses this to
	// register the async backfill hook trigger; PhaseQA returns a no-op.
	OnStart(ctx context.Context) func()

	// PrepareWorktree runs phase-specific pre-worktree steps (pool destroy,
	// QA archive). Returns (path, branch, nil) when a worktree is reused,
	// bypassing AddIssueWorktree; ("", "", nil) signals the caller to
	// proceed with the standard AddIssueWorktree path. Errors should be
	// wrapped in *preClaudeErr to carry the failure stage label.
	PrepareWorktree(ctx context.Context, owner, repo string, item projects.Item, worktreeToken string) (path, branch string, err error)

	// WriteContext writes the phase-appropriate issue context file and
	// returns its host path.
	WriteContext(ctx context.Context, owner, repo string, issueNumber int, issueBody, worktreePath string) (string, error)

	// ClaudeOptions returns the session flags (session ID, resume, model)
	// for this phase's claude invocation.
	ClaudeOptions(ctx context.Context, nameWithOwner string, issueNumber int, worktreePath string) (claudeRunOptions, error)

	// PreRun is called immediately before runClaude. PhaseQA uses it for
	// the /compact preflight; PhaseImpl is a no-op.
	PreRun(ctx context.Context, worktreePath string, opts claudeRunOptions, sbCfg WorkSandboxConfig)
}

// newPhaseHandler constructs the appropriate handler for opts.Phase.
func (r *Runner) newPhaseHandler(opts RunOptions) phaseHandler {
	switch opts.Phase {
	case PhaseQA:
		return &qaHandler{r: r}
	default:
		return &implHandler{r: r, mentionURL: opts.MentionURL}
	}
}

// runSetup holds the mutable state produced during Run's setup phase and
// consumed by the sandbox, proxy, and claude invocation steps.
type runSetup struct {
	worktreePath     string
	branchName       string
	contextFile      string
	prompt           string
	logPath          string
	debugPath        string
	logBase          string
	proxyLogPath     string
	eventsLogPath    string
	stopAttemptsPath string
	startedAt        time.Time
}

// preClaudeErr wraps a pre-claude failure with the stage label used by
// postPreClaudeFailureComment. setupBeforeClaude extracts it so each handler
// can carry the canonical stage name without requiring the caller to know it.
type preClaudeErr struct {
	stage string
	err   error
}

func (e *preClaudeErr) Error() string { return e.err.Error() }
func (e *preClaudeErr) Unwrap() error { return e.err }
