package pool

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProcess is a stand-in for the bwrap+claude process used in tests. It
// records every SendTurn call and lets the test control the result returned
// to the worker.
type fakeProcess struct {
	mu           sync.Mutex
	turns        []Turn
	respond      func(turn Turn) Result
	closed       bool
	closeDelay   time.Duration
	forcedKill   bool
	alive        atomic.Bool
	worktreePath string
}

func newFakeProcess() *fakeProcess {
	fp := &fakeProcess{}
	fp.alive.Store(true)
	fp.respond = func(turn Turn) Result {
		return Result{AssistantText: "ok:" + turn.Prompt}
	}
	return fp
}

func (f *fakeProcess) SendTurn(_ context.Context, turn Turn) Result {
	f.mu.Lock()
	f.turns = append(f.turns, turn)
	respond := f.respond
	f.mu.Unlock()
	return respond(turn)
}

func (f *fakeProcess) Close(_ context.Context, _ time.Duration) CloseReport {
	if f.closeDelay > 0 {
		time.Sleep(f.closeDelay)
	}
	f.mu.Lock()
	f.closed = true
	fk := f.forcedKill
	f.mu.Unlock()
	f.alive.Store(false)
	return CloseReport{ForcedKill: fk}
}

func (f *fakeProcess) Alive() bool          { return f.alive.Load() }
func (f *fakeProcess) SessionID() string    { return "" }
func (f *fakeProcess) WorktreePath() string { return f.worktreePath }

func (f *fakeProcess) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.turns)
}

func (f *fakeProcess) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func TestPool_EnqueueRunsTurnSequentially(t *testing.T) {
	fp := newFakeProcess()
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 4, 2*time.Second, 1*time.Second)

	resultChs := make([]chan Result, 3)
	for i := range resultChs {
		resultChs[i] = make(chan Result, 1)
		if err := p.enqueue(Turn{Prompt: "p", ResultCh: resultChs[i]}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}

	for i, ch := range resultChs {
		select {
		case r := <-ch:
			if r.Err != nil {
				t.Errorf("turn %d: unexpected err %v", i, r.Err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("turn %d: timed out waiting for result", i)
		}
	}
	if got := fp.calls(); got != 3 {
		t.Errorf("SendTurn called %d times, want 3", got)
	}

	p.destroy(context.Background(), "test-end")
	if !fp.isClosed() {
		t.Errorf("process not closed after destroy")
	}
}

func TestPool_EnqueueAfterDestroyFails(t *testing.T) {
	fp := newFakeProcess()
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 0, 1*time.Second, 1*time.Second)
	p.destroy(context.Background(), "test")

	err := p.enqueue(Turn{Prompt: "p", ResultCh: make(chan Result, 1)})
	if !errors.Is(err, errPoolDestroyed) {
		t.Errorf("enqueue after destroy err = %v, want errPoolDestroyed", err)
	}
}

func TestPool_DestroyIsIdempotent(t *testing.T) {
	fp := newFakeProcess()
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 0, 1*time.Second, 1*time.Second)
	p.destroy(context.Background(), "first")
	// Second call should be a no-op and must not panic on the
	// already-closed queue.
	p.destroy(context.Background(), "second")
}

func TestPool_DrainTimeoutForcesClose(t *testing.T) {
	fp := newFakeProcess()
	// Make SendTurn block longer than the drain timeout so destroy hits
	// the timeout branch.
	release := make(chan struct{})
	fp.respond = func(turn Turn) Result {
		<-release
		return Result{AssistantText: "late"}
	}
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 1, 100*time.Millisecond, 100*time.Millisecond)

	resultCh := make(chan Result, 1)
	if err := p.enqueue(Turn{Prompt: "p", ResultCh: resultCh}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// Give the worker a moment to actually pull the turn.
	time.Sleep(20 * time.Millisecond)

	start := time.Now()
	report := p.destroy(context.Background(), "drain-timeout-test")
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Errorf("destroy took %v, expected to bail near drainTimeout", elapsed)
	}
	if !fp.isClosed() {
		t.Errorf("process not closed after drain timeout")
	}
	// We didn't simulate SIGKILL fallback in the fake (forcedKill stays
	// false) — just confirm destroy returned the report we set.
	if report.ForcedKill {
		t.Errorf("ForcedKill = true, fake did not set it")
	}
	close(release)
}

func TestPool_ResultChCapOneNeverBlocks(t *testing.T) {
	// Verify that the worker's "give up if caller is gone" path uses
	// non-blocking send. We feed a Turn with an *unbuffered* ResultCh and
	// no reader; the worker should drop the result rather than hang.
	fp := newFakeProcess()
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 1, 1*time.Second, 1*time.Second)

	deadReader := make(chan Result) // unbuffered, no reader
	if err := p.enqueue(Turn{Prompt: "x", ResultCh: deadReader}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	// Subsequent turn should still be processed — i.e. the worker did not
	// hang on the dead reader.
	ch := make(chan Result, 1)
	if err := p.enqueue(Turn{Prompt: "y", ResultCh: ch}); err != nil {
		t.Fatalf("enqueue 2: %v", err)
	}
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("worker hung on dropped result; second turn never completed")
	}

	p.destroy(context.Background(), "test-end")
}

func TestPool_TouchUpdatesLastActive(t *testing.T) {
	fp := newFakeProcess()
	p := newPool(Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: PhaseQA},
		fp, 1, 1*time.Second, 1*time.Second)
	defer p.destroy(context.Background(), "test-end")

	before := p.lastActive()
	time.Sleep(10 * time.Millisecond)

	ch := make(chan Result, 1)
	if err := p.enqueue(Turn{Prompt: "x", ResultCh: ch}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	<-ch

	if !p.lastActive().After(before) {
		t.Errorf("lastActive did not advance after turn (before=%v, after=%v)",
			before, p.lastActive())
	}
}
