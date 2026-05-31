package pool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClaude simulates a long-running claude in stream-json mode for
// streamSession tests. It reads user JSON messages from in (cmd's
// stdin-side pipe), writes assistant + result events to out (cmd's
// stdout-side pipe), and supports scripted death (close stdout / inject
// an is_error result).
//
// The pool's worker serialises turns, so fakeClaude does the same: it
// processes one user message at a time off the read pump and only emits
// the configured reply after that message lands.
type fakeClaude struct {
	in        io.ReadCloser  // pumped by streamSession's stdin writes
	out       io.WriteCloser // streamSession's stdout reader
	sessionID string

	// replies is a buffered channel so enqueue is non-blocking from tests but
	// the run loop blocks on pop until a reply is available. Tests that want
	// to hold a Send (e.g. ctx-cancel / re-entrancy) simply don't enqueue.
	replies chan fakeReply
	died    chan struct{}
	dieOnce sync.Once
}

type fakeReply struct {
	assistantText  string
	isError        bool
	apiErrorStatus int
	// closeOutAfter, when true, instructs fakeClaude to close out (simulate
	// process death) instead of writing a result event. assistantText is
	// still emitted first so the test can verify partial-output behavior.
	closeOutAfter bool
}

func newFakeClaude(sessionID string) (*fakeClaude, io.WriteCloser, io.ReadCloser) {
	// inR ←─ user JSON ─ inW       (streamSession.stdin = inW)
	// outR ─ events ──→ outW       (streamSession.stdout = outR)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	fc := &fakeClaude{
		in:        inR,
		out:       outW,
		sessionID: sessionID,
		replies:   make(chan fakeReply, 32),
		died:      make(chan struct{}),
	}
	go fc.run()
	return fc, inW, outR
}

// enqueue queues a reply to be emitted for the next user message.
func (fc *fakeClaude) enqueue(r fakeReply) {
	fc.replies <- r
}

// pop blocks until a reply is enqueued or the fake is dying.
func (fc *fakeClaude) pop() (fakeReply, bool) {
	select {
	case r := <-fc.replies:
		return r, true
	case <-fc.died:
		return fakeReply{}, false
	}
}

func (fc *fakeClaude) die() {
	fc.dieOnce.Do(func() {
		close(fc.died)
		_ = fc.out.Close()
	})
}

func (fc *fakeClaude) run() {
	defer fc.dieOnce.Do(func() {
		close(fc.died)
		_ = fc.out.Close()
	})
	dec := json.NewDecoder(fc.in)
	for {
		var msg struct {
			Type    string `json:"type"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := dec.Decode(&msg); err != nil {
			return
		}
		reply, ok := fc.pop()
		if !ok {
			// Dying — bail out so streamSession sees EOF.
			return
		}
		if reply.assistantText != "" {
			fc.writeAssistant(reply.assistantText)
		}
		if reply.closeOutAfter {
			return // closes outW → streamSession sees EOF → dead
		}
		fc.writeResult(reply.assistantText, reply.isError, reply.apiErrorStatus)
	}
}

func (fc *fakeClaude) writeAssistant(text string) {
	ev := streamEvent{
		Type:      "assistant",
		SessionID: fc.sessionID,
	}
	ev.Message.Content = []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{{Type: "text", Text: text}}
	data, _ := json.Marshal(ev)
	data = append(data, '\n')
	_, _ = fc.out.Write(data)
}

func (fc *fakeClaude) writeResult(text string, isError bool, apiStatus int) {
	ev := streamEvent{
		Type:           "result",
		SessionID:      fc.sessionID,
		IsError:        isError,
		APIErrorStatus: apiStatus,
	}
	ev.Message.Content = []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{{Type: "text", Text: text}}
	data, _ := json.Marshal(ev)
	data = append(data, '\n')
	_, _ = fc.out.Write(data)
}

// --- Tests ---

func TestStreamSession_HappyPath(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-001")
	fc.enqueue(fakeReply{assistantText: "hello back"})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err: %v", res.Err)
	}
	if res.AssistantText != "hello back" {
		t.Errorf("AssistantText = %q, want %q", res.AssistantText, "hello back")
	}
	if got := s.SessionID(); got != "sess-001" {
		t.Errorf("SessionID = %q, want sess-001", got)
	}
}

func TestStreamSession_MultipleTurns(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-multi")
	fc.enqueue(fakeReply{assistantText: "reply 1"})
	fc.enqueue(fakeReply{assistantText: "reply 2"})
	fc.enqueue(fakeReply{assistantText: "reply 3"})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	for i, want := range []string{"reply 1", "reply 2", "reply 3"} {
		res := s.Send(context.Background(), fmt.Sprintf("prompt %d", i+1))
		if res.Err != nil {
			t.Fatalf("Send #%d: %v", i+1, res.Err)
		}
		if res.AssistantText != want {
			t.Errorf("turn %d AssistantText = %q, want %q", i+1, res.AssistantText, want)
		}
	}
}

func TestStreamSession_ProcessDeathDuringTurn(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-die")
	// First turn: emit partial assistant text then close stdout (death).
	fc.enqueue(fakeReply{assistantText: "partial output", closeOutAfter: true})

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "trigger death")
	if res.Err == nil {
		t.Fatalf("Send: expected ErrProcessDead, got nil")
	}
	if !errors.Is(res.Err, ErrProcessDead) {
		t.Errorf("err = %v, want errors.Is(ErrProcessDead)", res.Err)
	}
	// Subsequent Send must also fail fast with ErrProcessDead.
	res2 := s.Send(context.Background(), "after death")
	if !errors.Is(res2.Err, ErrProcessDead) {
		t.Errorf("post-death Send err = %v, want ErrProcessDead", res2.Err)
	}
}

func TestStreamSession_ProcessDeathBeforeAnyTurn(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-pre-die")
	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	// Kill the fake before any Send.
	fc.die()

	// Reader should observe EOF and close doneCh.
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("session.Done did not fire after process death")
	}

	res := s.Send(context.Background(), "anyone home")
	if !errors.Is(res.Err, ErrProcessDead) {
		t.Errorf("err = %v, want errors.Is(ErrProcessDead)", res.Err)
	}
}

func TestStreamSession_ContextCancelDuringTurn(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-ctx")
	// Do NOT enqueue a reply — fakeClaude blocks on the next decode after
	// stdin write, so the Send call hangs until ctx cancels.
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	// Enqueue late so the decode loop is parked on the next message read
	// and the result never lands before ctx cancels.
	go func() {
		time.Sleep(500 * time.Millisecond)
		fc.enqueue(fakeReply{assistantText: "too late"})
	}()

	start := time.Now()
	res := s.Send(ctx, "wait for me")
	elapsed := time.Since(start)
	if !errors.Is(res.Err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", res.Err)
	}
	if elapsed > 400*time.Millisecond {
		t.Errorf("Send did not return promptly on ctx cancel: %v", elapsed)
	}
}

func TestStreamSession_ResultIsErrorSurfaces(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-auth401")
	fc.enqueue(fakeReply{assistantText: "", isError: true, apiErrorStatus: 401})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err == nil {
		t.Fatalf("Send: expected error on is_error result, got nil")
	}
	if !strings.Contains(res.Err.Error(), "401") {
		t.Errorf("err = %v, want error mentioning api_status=401", res.Err)
	}
}

func TestStreamSession_SerialContractRejectsReentrantSend(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-serial")
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	// Block the first Send by withholding the reply.
	first := make(chan Result, 1)
	go func() {
		first <- s.Send(context.Background(), "first")
	}()
	// Give the first Send time to enter the wait.
	time.Sleep(50 * time.Millisecond)

	// A concurrent Send must be rejected with errAnotherTurnInFlight.
	res2 := s.Send(context.Background(), "second")
	if !errors.Is(res2.Err, errAnotherTurnInFlight) {
		t.Errorf("concurrent Send err = %v, want errAnotherTurnInFlight", res2.Err)
	}

	// Unblock the first Send and assert it completes cleanly.
	fc.enqueue(fakeReply{assistantText: "first reply"})
	r1 := <-first
	if r1.Err != nil {
		t.Errorf("first Send: %v", r1.Err)
	}
	if r1.AssistantText != "first reply" {
		t.Errorf("first AssistantText = %q", r1.AssistantText)
	}
}

// TestStreamSession_Auth401_SetsIsAuth401 verifies that a result event with
// is_error=true and api_error_status=401 sets Result.IsAuth401=true so the
// dispatcher can route to the fallback path (#280) instead of posting the
// raw authentication error text to GitHub.
func TestStreamSession_Auth401_SetsIsAuth401(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-auth-flag")
	const errText = "Failed to authenticate. API Error: 401 Invalid authentication credentials"
	fc.enqueue(fakeReply{assistantText: errText, isError: true, apiErrorStatus: 401})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err == nil {
		t.Fatalf("Send: expected error on 401 result, got nil")
	}
	if !res.IsAuth401 {
		t.Errorf("IsAuth401 = false, want true for api_error_status=401")
	}
	if res.AssistantText != errText {
		t.Errorf("AssistantText = %q, want raw error text still accessible (for log context)", errText)
	}
}

// TestStreamSession_NonAuth_IsAuth401False verifies that non-401 errors do
// NOT set IsAuth401 so the dispatcher does not misclassify other error types.
func TestStreamSession_NonAuth_IsAuth401False(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-500")
	fc.enqueue(fakeReply{isError: true, apiErrorStatus: 500})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err == nil {
		t.Fatalf("expected error on is_error=true, got nil")
	}
	if res.IsAuth401 {
		t.Errorf("IsAuth401 = true for api_error_status=500, want false")
	}
}

// --- is_error=false text-only session limit detection (#515) ---

// TestStreamSession_TextOnlySessionLimit_ContextWindow asserts that when Claude
// emits is_error=false but the accumulated assistant text contains a context
// window limit phrase, Result.IsSessionLimit is set to true so dispatchViaPool
// skips recordTurn.
func TestStreamSession_TextOnlySessionLimit_ContextWindow(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-text-limit")
	fc.enqueue(fakeReply{
		assistantText: "The context window is full. I cannot continue this conversation.",
		isError:       false,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err for text-only session limit: %v", res.Err)
	}
	if !res.IsSessionLimit {
		t.Errorf("IsSessionLimit = false, want true for context-window-full assistant text")
	}
}

// TestStreamSession_TextOnlySessionLimit_MaxContextLength asserts detection of
// the "maximum context length" phrase pattern.
func TestStreamSession_TextOnlySessionLimit_MaxContextLength(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-max-ctx")
	fc.enqueue(fakeReply{
		assistantText: "This conversation has reached the maximum context length.",
		isError:       false,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err: %v", res.Err)
	}
	if !res.IsSessionLimit {
		t.Errorf("IsSessionLimit = false, want true for maximum context length text")
	}
}

// TestStreamSession_TextOnlySessionLimit_Japanese asserts detection of Japanese
// session limit phrases in accumulated assistant text.
func TestStreamSession_TextOnlySessionLimit_Japanese(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-ja-limit")
	fc.enqueue(fakeReply{
		assistantText: "コンテキスト長の上限に達しました。新しい会話を開始してください。",
		isError:       false,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err: %v", res.Err)
	}
	if !res.IsSessionLimit {
		t.Errorf("IsSessionLimit = false, want true for Japanese context limit text")
	}
}

// TestStreamSession_TextOnly_NormalReply_NotSessionLimit asserts that a normal
// is_error=false assistant reply does NOT set IsSessionLimit.
func TestStreamSession_TextOnly_NormalReply_NotSessionLimit(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-normal")
	fc.enqueue(fakeReply{
		assistantText: "Here is a helpful response to your question.",
		isError:       false,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err: %v", res.Err)
	}
	if res.IsSessionLimit {
		t.Errorf("IsSessionLimit = true for normal reply, want false")
	}
}

// TestStreamSession_TextOnly_WillNotExceedSessionLimit_NotSessionLimit is the
// key negative guard from the issue DoD: "I will not exceed the session limit"
// must NOT be detected as a session limit.
func TestStreamSession_TextOnly_WillNotExceedSessionLimit_NotSessionLimit(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-negative")
	fc.enqueue(fakeReply{
		assistantText: "I will not exceed the session limit you set.",
		isError:       false,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err != nil {
		t.Fatalf("Send: unexpected err: %v", res.Err)
	}
	if res.IsSessionLimit {
		t.Errorf("IsSessionLimit = true for 'will not exceed' phrase, want false")
	}
}

// TestStreamSession_IsError_NonSessionLimit_IsSessionLimitFalse is a
// regression guard: is_error=true results that are NOT session limits must not
// set IsSessionLimit. The is_error=true session-limit detection path relies on
// the result event's "subtype"/"result" fields that the fake does not emit, so
// that path is exercised at the sessionlimit.IsResultSessionLimit unit-test
// level rather than here.
func TestStreamSession_IsError_NonSessionLimit_IsSessionLimitFalse(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-error-non-limit")
	fc.enqueue(fakeReply{
		assistantText:  "An unexpected error occurred.",
		isError:        true,
		apiErrorStatus: 0,
	})
	defer fc.die()

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "hi")
	if res.Err == nil {
		t.Fatalf("Send: expected error on is_error=true result, got nil")
	}
	if res.IsSessionLimit {
		t.Errorf("IsSessionLimit = true for generic is_error=true, want false")
	}
}

func TestStreamSession_LargeAssistantConcat(t *testing.T) {
	fc, stdin, stdout := newFakeClaude("sess-big")
	// fakeClaude only emits one assistant event per turn, so verify that
	// path. Multi-chunk concat is covered indirectly by the streamEvent
	// handler iterating over Content[].
	defer fc.die()

	big := strings.Repeat("x", 32*1024)
	fc.enqueue(fakeReply{assistantText: big})

	s := newStreamSession(stdin, stdout)
	defer func() { _ = s.Close() }()

	res := s.Send(context.Background(), "speak")
	if res.Err != nil {
		t.Fatalf("Send: %v", res.Err)
	}
	if len(res.AssistantText) != len(big) {
		t.Errorf("AssistantText len = %d, want %d", len(res.AssistantText), len(big))
	}
}
