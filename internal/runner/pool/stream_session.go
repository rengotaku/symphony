package pool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

// streamSession wires a single claude `--input-format stream-json
// --output-format stream-json` long-running process to the Pool. It owns
// the stdin / stdout halves of the conversation and demultiplexes stream-json
// events into per-turn Results.
//
// Concurrency contract:
//
//   - The Pool's per-pool worker goroutine calls Send sequentially (one turn
//     at a time). streamSession enforces this and rejects re-entrant Send
//     with an explicit error instead of silently interleaving turns.
//   - One background goroutine (readerLoop) drains stdout and dispatches
//     events to the in-flight turn under mu.
//   - Close is safe to call from any goroutine. It is idempotent and closes
//     stdin; the readerLoop exits naturally on EOF and signals via Done().
//
// streamSession does NOT manage the underlying process — it knows nothing
// about exec.Cmd, signals, or wait codes. Wrapping that lifecycle is
// claudeProcess's job. The separation lets unit tests drive the session
// over an in-memory pipe pair without a subprocess.
type streamSession struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser

	mu          sync.Mutex
	currentTurn *turnState

	deadOnce sync.Once
	deadErr  error
	doneCh   chan struct{}

	sessionMu sync.RWMutex
	sessionID string
}

// turnState is the per-turn accumulator the reader writes into. assistant
// events append to accText; the first `result` event closes done and
// captures the raw payload + error flag.
type turnState struct {
	accText        strings.Builder
	rawResult      []byte
	isError        bool
	apiErrorStatus int
	doneCh         chan struct{}
}

// streamEvent is the minimal slice of the claude stream-json envelope this
// package cares about. Defined locally so the pool package does not depend
// on the runner package's internal streamEvent shape.
type streamEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	Message   struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	IsError        bool `json:"is_error,omitempty"`
	APIErrorStatus int  `json:"api_error_status,omitempty"`
}

// newStreamSession starts the reader goroutine and returns a session ready
// for Send. The caller retains ownership of stdin/stdout — Close on the
// returned session closes stdin but leaves stdout alone (the reader exits
// on its EOF; the caller is expected to Close stdout via the wrapping
// process's Wait).
func newStreamSession(stdin io.WriteCloser, stdout io.ReadCloser) *streamSession {
	s := &streamSession{
		stdin:  stdin,
		stdout: stdout,
		doneCh: make(chan struct{}),
	}
	go s.readerLoop()
	return s
}

// errAnotherTurnInFlight is returned by Send if the caller violates the
// pool's serialization contract (more than one Send in flight at a time).
// The pool worker drains the queue sequentially so this should never fire
// in production; we surface it explicitly rather than blocking so a
// misbehaving caller fails loudly during development.
var errAnotherTurnInFlight = errors.New("stream session: another turn already in flight")

// Send writes a stream-json user message to stdin and blocks until the
// matching result event arrives on stdout. ctx cancellation aborts the
// wait (the late result, if any, is discarded). Process death (stdout EOF)
// also unblocks Send with ErrProcessDead so the caller can route to the
// fallback path (#221).
func (s *streamSession) Send(ctx context.Context, prompt string) Result {
	select {
	case <-s.doneCh:
		return Result{Err: fmt.Errorf("stream session: %w", ErrProcessDead)}
	default:
	}

	ts := &turnState{doneCh: make(chan struct{})}

	s.mu.Lock()
	if s.currentTurn != nil {
		s.mu.Unlock()
		return Result{Err: errAnotherTurnInFlight}
	}
	s.currentTurn = ts
	s.mu.Unlock()
	defer s.clearTurn()

	msg := struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}{Type: "user"}
	msg.Message.Role = "user"
	msg.Message.Content = prompt

	data, err := json.Marshal(msg)
	if err != nil {
		return Result{Err: fmt.Errorf("stream session: marshal user message: %w", err)}
	}
	data = append(data, '\n')

	if _, err := s.stdin.Write(data); err != nil {
		s.markDead(fmt.Errorf("stdin write: %w", err))
		return Result{Err: fmt.Errorf("stream session: %w", ErrProcessDead)}
	}

	select {
	case <-ts.doneCh:
		res := Result{
			AssistantText: ts.accText.String(),
			RawResult:     ts.rawResult,
		}
		if ts.isError {
			res.Err = fmt.Errorf("stream session: claude reported error (api_status=%d)", ts.apiErrorStatus)
			if ts.apiErrorStatus == 401 {
				res.IsAuth401 = true
			}
			if isPoolSessionLimit(ts.rawResult) {
				res.IsSessionLimit = true
			}
		}
		return res
	case <-ctx.Done():
		return Result{Err: ctx.Err()}
	case <-s.doneCh:
		return Result{Err: fmt.Errorf("stream session: %w", ErrProcessDead)}
	}
}

// clearTurn drops the current turn pointer so the reader stops dispatching
// late events into a Result the caller has already consumed.
func (s *streamSession) clearTurn() {
	s.mu.Lock()
	s.currentTurn = nil
	s.mu.Unlock()
}

// Close shuts the writer half of the conversation. Idempotent. Returns
// after closing stdin; the reader exits independently on its EOF (the
// wrapping process's Wait blocks until then).
func (s *streamSession) Close() error {
	return s.stdin.Close()
}

// Done returns a channel that closes after the reader goroutine has
// observed stdout EOF (graceful process exit) or an unrecoverable read
// error (claude crashed). The wrapping process uses this in conjunction
// with cmd.Wait() to bound Close.
func (s *streamSession) Done() <-chan struct{} {
	return s.doneCh
}

// DeadErr returns the error the reader observed when stdout closed, or nil
// if the reader has not yet exited or exited on plain EOF. Useful for
// log fields after Done() fires.
func (s *streamSession) DeadErr() error {
	select {
	case <-s.doneCh:
		return s.deadErr
	default:
		return nil
	}
}

// SessionID returns the UUID claude is using for this session, populated
// from the first event that carries `session_id`. Empty until the first
// event arrives.
func (s *streamSession) SessionID() string {
	s.sessionMu.RLock()
	defer s.sessionMu.RUnlock()
	return s.sessionID
}

// readerLoop drains stdout line-by-line, dispatches events to the in-flight
// turn, and signals death on EOF / read error. Exactly one of these
// goroutines exists per session.
func (s *streamSession) readerLoop() {
	scanner := bufio.NewScanner(s.stdout)
	// Tool result events can be large (e.g. full file reads). Allow up to
	// 16 MiB per line; the initial 1 MiB buffer grows as needed.
	scanner.Buffer(make([]byte, 1<<20), 1<<24)

	for scanner.Scan() {
		raw := bytes.Clone(scanner.Bytes())
		var ev streamEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			// Tolerate malformed lines — claude is the source of truth
			// for stream-json validity; we log and continue rather than
			// fail the in-flight turn on a single unparseable line.
			slog.Debug("pool: stream-json parse failed", "err", err, "line", string(raw))
			continue
		}
		s.handleEvent(raw, ev)
	}

	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	s.markDead(err)
}

// handleEvent dispatches a parsed stream-json event into the current turn.
// session_id is captured from any event that carries it. assistant text is
// concatenated; the first result event closes the turn's doneCh.
func (s *streamSession) handleEvent(raw []byte, ev streamEvent) {
	if ev.SessionID != "" {
		s.sessionMu.Lock()
		if s.sessionID == "" {
			s.sessionID = ev.SessionID
		}
		s.sessionMu.Unlock()
	}

	s.mu.Lock()
	ts := s.currentTurn
	s.mu.Unlock()
	if ts == nil {
		// Pre-Send banner events (system / first-turn auto-inject from
		// --resume) land here. Nothing to record yet.
		return
	}

	switch ev.Type {
	case "assistant":
		for _, c := range ev.Message.Content {
			if c.Type == "text" {
				ts.accText.WriteString(c.Text)
			}
		}
	case "result":
		ts.rawResult = raw
		ts.isError = ev.IsError
		ts.apiErrorStatus = ev.APIErrorStatus
		select {
		case <-ts.doneCh:
		default:
			close(ts.doneCh)
		}
	}
}

// isPoolSessionLimit reports whether raw is a pool stream-json result event
// that indicates the session hit its context-length or turn limit.
// Mirrors the detection logic in runner.isSessionLimitResponse — kept local
// to avoid a circular import between pool and runner packages.
func isPoolSessionLimit(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var env struct {
		IsError        bool   `json:"is_error"`
		Subtype        string `json:"subtype"`
		Result         string `json:"result"`
		APIErrorStatus int    `json:"api_error_status"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	if !env.IsError || env.APIErrorStatus != 0 {
		return false
	}
	if env.Subtype == "error_max_turns" {
		return true
	}
	lower := strings.ToLower(env.Result)
	return strings.Contains(lower, "session") &&
		(strings.Contains(lower, "maximum") || strings.Contains(lower, "limit") || strings.Contains(lower, "length"))
}

// markDead closes doneCh exactly once and fails any in-flight turn so a
// Send waiting on ts.doneCh unblocks promptly. Idempotent.
func (s *streamSession) markDead(reason error) {
	s.deadOnce.Do(func() {
		s.deadErr = reason
		close(s.doneCh)

		s.mu.Lock()
		ts := s.currentTurn
		s.mu.Unlock()
		if ts != nil {
			select {
			case <-ts.doneCh:
			default:
				ts.isError = true
				close(ts.doneCh)
			}
		}
	})
}
