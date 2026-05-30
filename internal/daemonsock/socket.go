// Package daemonsock exposes the symphony daemon's GitHub App installation
// token to local CLI callers (`symphony clone`, `symphony tree ...`) over a
// Unix domain socket so users do not have to set `--token` / env vars when
// the daemon is already running (#99 Phase 2, decision: option (A)).
//
// Wire format: a minimal HTTP server over unix(7) with one route:
//
//	GET /token  → 200 {"token":"ghs_..."}
//
// Socket path defaults to `~/.config/symphony/daemon.sock`, override via
// SYMPHONY_SOCKET_PATH (used by tests and operators with non-default $HOME
// layouts). The socket file is chmod 0600 so other UIDs on the host cannot
// read the token by dialing it.
package daemonsock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// MinTokenTTL is how much remaining lifetime a token must have before we
// hand it to a CLI caller. 10 minutes mirrors #76's sandbox threshold so a
// `symphony clone` that kicks off a long `git clone` does not race its own
// token expiry.
const MinTokenTTL = 10 * time.Minute

// TokenSource is the daemon-side capability the socket server needs. The
// production implementation lives in internal/bot; keeping the interface
// here lets tests inject a fake without dragging the bot package in.
type TokenSource interface {
	InstallationTokenWithMinTTL(ctx context.Context, minRemaining time.Duration) (string, error)
}

// DefaultSocketPath returns the canonical path used by both daemon and
// CLI: SYMPHONY_SOCKET_PATH if set, else `~/.config/symphony/daemon.sock`.
// Returning an error (rather than panicking) keeps the daemon startup path
// honest about UserHomeDir failures, which do happen in stripped-down
// container environments.
func DefaultSocketPath() (string, error) {
	if p := os.Getenv("SYMPHONY_SOCKET_PATH"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("daemonsock: home dir: %w", err)
	}
	return filepath.Join(home, ".config", "symphony", "daemon.sock"), nil
}

// Server is the daemon-side socket listener. Wire it up once per daemon
// process in cmd/daemon.go; Serve blocks until the supplied ctx is done.
type Server struct {
	source       TokenSource
	listener     net.Listener
	srv          *http.Server
	path         string
	cancelDaemon func() // set via WithShutdownCancel; nil means no-op
}

// NewServer prepares a listener at sockPath. Any stale file at that path
// is removed first (a previous daemon crash leaves an orphan socket that
// would otherwise make Listen fail with EADDRINUSE).
func NewServer(sockPath string, src TokenSource) (*Server, error) {
	if src == nil {
		return nil, errors.New("daemonsock: TokenSource is required")
	}
	if sockPath == "" {
		return nil, errors.New("daemonsock: sockPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("daemonsock: mkdir %s: %w", filepath.Dir(sockPath), err)
	}
	// Best-effort cleanup of a stale socket from a prior crash. We ignore
	// "not exist"; any other error will surface from net.Listen below.
	_ = os.Remove(sockPath)
	l, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("daemonsock: listen %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("daemonsock: chmod %s: %w", sockPath, err)
	}

	s := &Server{source: src, listener: l, path: sockPath}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/shutdown", s.handleShutdown)
	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s, nil
}

// WithShutdownCancel wires the daemon root-context cancel into the server.
// When POST /shutdown is received, fn is called once so the daemon exits
// through its normal SIGTERM graceful-shutdown path. context.CancelFunc is
// already idempotent, so multiple POST /shutdown calls are safe.
func (s *Server) WithShutdownCancel(fn func()) *Server {
	s.cancelDaemon = fn
	return s
}

// Path returns the socket path the server is listening on. Useful for log
// lines and end-to-end tests that need to dial back in.
func (s *Server) Path() string { return s.path }

// Serve runs the HTTP server until ctx is cancelled. On cancel it issues a
// graceful Shutdown (max 3 s) and removes the socket file so the next
// daemon start does not see an orphan.
func (s *Server) Serve(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		err := s.srv.Serve(s.listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutdownCtx)
		// Wait for Serve to return to keep error semantics tidy.
		<-errCh
		_ = os.Remove(s.path)
		return nil
	case err := <-errCh:
		_ = os.Remove(s.path)
		return err
	}
}

// handleShutdown implements POST /shutdown. It returns 202 Accepted
// immediately and then cancels the daemon root context so the process exits
// through the existing SIGTERM graceful-shutdown path (DB close, socket
// unlink, goroutine drain). Calling it a second time while shutdown is
// already in progress is safe — context.CancelFunc is idempotent.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	if s.cancelDaemon != nil {
		s.cancelDaemon()
	}
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tok, err := s.source.InstallationTokenWithMinTTL(r.Context(), MinTokenTTL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": tok})
}

// FetchToken dials the daemon socket at sockPath and returns a fresh
// installation token. The returned token is guaranteed (by the server) to
// have at least MinTokenTTL of remaining lifetime.
//
// Returns os.ErrNotExist (wrapped) when no socket file exists, so the CLI
// can degrade gracefully to "daemon not running" without surfacing the
// raw unix(7) error to the user.
func FetchToken(ctx context.Context, sockPath string) (string, error) {
	if _, err := os.Stat(sockPath); err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("daemonsock: socket %s not found (daemon not running?): %w", sockPath, os.ErrNotExist)
		}
		return "", fmt.Errorf("daemonsock: stat %s: %w", sockPath, err)
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	httpc := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/token", http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return "", fmt.Errorf("daemonsock: GET /token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("daemonsock: status %d: %s", resp.StatusCode, body)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("daemonsock: decode response: %w", err)
	}
	if out.Token == "" {
		return "", errors.New("daemonsock: empty token in response")
	}
	return out.Token, nil
}
