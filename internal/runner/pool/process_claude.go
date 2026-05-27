package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// claudeProcess is the production Process implementation: it wraps a
// long-running bwrap+claude process running in bidirectional stream-json
// mode and dispatches turns through streamSession.
//
// The exec.Cmd is set up with Setpgid so Close can SIGTERM the whole
// process group (bwrap → tinyproxy children → claude). PoC #229 verified
// that SIGTERM to the group lets claude's SessionEnd hook complete before
// exit; SIGKILL skips it.
//
// claudeProcess satisfies pool.Process.
type claudeProcess struct {
	cmd          *exec.Cmd
	session      *streamSession
	worktreePath string

	// stderr is the optional sink for the bwrap+claude stderr stream. Held
	// here so Close can flush + close it after Wait returns.
	stderr io.Closer

	// waitDone is closed by waitLoop after cmd.Wait returns. waitErr +
	// exitCode are populated before the close so a reader on waitDone sees
	// consistent values.
	waitDone chan struct{}
	waitErr  error
	exitCode atomic.Int32

	closeOnce sync.Once
}

// newClaudeProcess starts the command and wraps it in a Process. The cmd
// must already have stdin/stdout/stderr configured to the caller's
// preference *before* this call — newClaudeProcess installs pipes for
// stdin and stdout via StdinPipe / StdoutPipe and starts the process.
//
// worktreePath is stored on the returned claudeProcess and exposed via
// WorktreePath() so the issue-close handler can pass it to SummarizeWithClaude.
//
// On error the caller's cmd is left in whatever state Go's exec package
// left it; newClaudeProcess does not attempt to clean up partial state
// (start failures are deterministic and not racy).
func newClaudeProcess(cmd *exec.Cmd, stderr io.Closer, worktreePath string) (*claudeProcess, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("pool process: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("pool process: stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("pool process: start: %w", err)
	}

	p := &claudeProcess{
		cmd:          cmd,
		session:      newStreamSession(stdin, stdout),
		worktreePath: worktreePath,
		stderr:       stderr,
		waitDone:     make(chan struct{}),
	}
	p.exitCode.Store(-1)
	go p.waitLoop()
	return p, nil
}

// waitLoop runs cmd.Wait in its own goroutine so SendTurn callers and
// Close can be unblocked by death detection independently of who is
// holding the process struct.
func (p *claudeProcess) waitLoop() {
	defer close(p.waitDone)
	err := p.cmd.Wait()
	p.waitErr = err
	exit := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			exit = 1
		}
	}
	p.exitCode.Store(int32(exit))
}

// SendTurn implements pool.Process. It delegates to the session and
// converts session-side death signals into ErrProcessDead so the pool
// worker can route the next dispatch to the fallback path (#221).
func (p *claudeProcess) SendTurn(ctx context.Context, turn Turn) Result {
	return p.session.Send(ctx, turn.Prompt)
}

// Alive reports whether the underlying process is still running. The
// answer is derived from the wait goroutine state: once cmd.Wait returns
// the process is by definition not alive. Stdout EOF without exit (rare;
// would mean claude closed stdout without exiting) is also surfaced as
// "not alive" via the session's done channel.
func (p *claudeProcess) Alive() bool {
	select {
	case <-p.waitDone:
		return false
	case <-p.session.Done():
		return false
	default:
		return true
	}
}

// SessionID returns the claude session UUID captured from the first
// stream-json event. Empty before any event has arrived. The dispatcher
// wiring layer (PR-B) uses this when constructing the FallbackFunc
// closure so the on-demand fallback can --resume the same transcript.
func (p *claudeProcess) SessionID() string {
	return p.session.SessionID()
}

// WorktreePath returns the host filesystem path of the worktree this process
// was started in. Set at spawn time via newClaudeProcess and immutable.
func (p *claudeProcess) WorktreePath() string {
	return p.worktreePath
}

// Close gracefully shuts the process down:
//
//  1. Close stdin so claude observes EOF and exits cleanly after draining
//     any in-flight turn (PoC #233 confirmed stdin EOF is not a kill).
//  2. SIGTERM the process group (Setpgid was set at spawn) as a backup in
//     case claude is wedged.
//  3. Wait up to grace for the wait goroutine to fire.
//  4. SIGKILL the group if grace expires; report ForcedKill=true so the
//     caller can metric / log the SessionEnd-skipped path (PoC #229).
//
// Close is idempotent. The first call performs the shutdown; subsequent
// callers wait for waitDone and read the same CloseReport.
func (p *claudeProcess) Close(ctx context.Context, grace time.Duration) CloseReport {
	p.closeOnce.Do(func() {
		_ = p.session.Close()
		if p.cmd.Process != nil {
			pid := p.cmd.Process.Pid
			// Best-effort: process group may already be gone.
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		}
	})

	forcedKill := false
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-p.waitDone:
	case <-timer.C:
		forcedKill = true
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
		// Wait for the kill to take effect, bounded by ctx so Close cannot
		// outlive Manager.Close's overall budget.
		select {
		case <-p.waitDone:
		case <-ctx.Done():
		}
	case <-ctx.Done():
		// Caller's deadline expired before grace; escalate to SIGKILL so
		// we never leak a process across daemon shutdown.
		forcedKill = true
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
		select {
		case <-p.waitDone:
		case <-time.After(2 * time.Second):
		}
	}

	if p.stderr != nil {
		_ = p.stderr.Close()
	}

	return CloseReport{
		ForcedKill: forcedKill,
		ExitCode:   int(p.exitCode.Load()),
		Err:        p.waitErr,
	}
}
