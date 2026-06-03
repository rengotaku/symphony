// Package headroom manages the lifecycle of the opt-in headroom
// context-compression proxy (#628).
//
// Unlike internal/proxy (tinyproxy), which spins up one short-lived process
// per run, headroom is a long-lived shared service: its first request triggers
// a ~20s warm-up (compression model load), so a per-run startup would add that
// cost to every run. The daemon therefore starts a single Manager once and
// keeps it alive for the whole daemon lifetime — modeled on the long-lived
// goroutines in cmd/daemon.go (startMetricsListener / startTokenSocket).
//
// symphony does NOT own headroom's packaging: the operator pre-installs it
// (e.g. `pip install "headroom-ai[proxy]"` into a venv) and supplies the launch
// command via headroom.bin. The Manager only starts, health-checks, monitors,
// and stops that process.
package headroom

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Host is the loopback interface headroom binds to. Sandbox claude reaches it
// via --share-net loopback sharing (#625 Decision Log #3), so it must never be
// exposed beyond localhost.
const Host = "127.0.0.1"

// healthPath is headroom's liveness endpoint. Confirmed reachable in the #625
// PoC (`GET /livez`); the proxy does not listen until the compression model has
// finished loading, so a successful probe doubles as the warm-up gate.
const healthPath = "/livez"

// defaultReadyTimeout bounds the wait for headroom to become healthy. The #625
// PoC measured ~20s warm-up; 60s leaves margin for a cold model cache without
// hanging daemon startup indefinitely.
const defaultReadyTimeout = 60 * time.Second

// stopGrace is how long Stop waits after SIGTERM before escalating to SIGKILL.
const stopGrace = 5 * time.Second

// Options configures a Manager.
type Options struct {
	// Bin is the operator-supplied launch command (program + optional args),
	// e.g. "~/headroom-poc/venv/bin/headroom proxy --port 8787". It is split on
	// whitespace; a leading "~" or "$HOME" on the program path is expanded.
	Bin string
	// Port is the loopback port headroom listens on; Bin must be configured to
	// listen on this same port. Used for the health poll and BaseURL().
	Port int
	// Mode is "token" or "cache" — carried for logging / downstream wiring.
	Mode string
	// ReadyTimeout bounds the warm-up wait in Start. Zero → defaultReadyTimeout.
	ReadyTimeout time.Duration
}

// Manager owns the headroom proxy process lifecycle.
type Manager struct {
	bin          string
	port         int
	mode         string
	readyTimeout time.Duration
	httpClient   *http.Client
	cmd          *exec.Cmd
	// exited is closed once cmd.Wait() returns; waitErr holds its result.
	// A closed channel can be received any number of times, so both Stop and
	// waitReady can observe process exit without racing to consume a single
	// value — Stop stays safe to call repeatedly and after a natural exit.
	exited  chan struct{}
	waitErr error
}

// New validates opts and returns a Manager. It does not start any process.
func New(opts Options) (*Manager, error) {
	if strings.TrimSpace(opts.Bin) == "" {
		return nil, fmt.Errorf("headroom: bin is empty")
	}
	if opts.Port < 1 || opts.Port > 65535 {
		return nil, fmt.Errorf("headroom: port %d out of range (1..65535)", opts.Port)
	}
	timeout := opts.ReadyTimeout
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}
	return &Manager{
		bin:          opts.Bin,
		port:         opts.Port,
		mode:         opts.Mode,
		readyTimeout: timeout,
		// Per-probe timeout is short so a hung headroom does not stall the
		// readiness loop; the loop's own deadline bounds total wait.
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}, nil
}

// BaseURL returns the proxy's base URL (e.g. "http://127.0.0.1:8787"). It is
// valid before Start — the port is fixed at construction — so callers wiring
// ANTHROPIC_BASE_URL can read it without racing the warm-up.
func (m *Manager) BaseURL() string {
	return fmt.Sprintf("http://%s:%d", Host, m.port)
}

// Mode returns the configured compression mode ("token" or "cache").
func (m *Manager) Mode() string { return m.mode }

// Start launches headroom.bin and blocks until /livez reports healthy, the
// process exits, the context is cancelled, or ReadyTimeout elapses. ctx bounds
// only the readiness wait; it does not terminate the process (use Stop).
func (m *Manager) Start(ctx context.Context) error {
	argv, err := splitCommand(m.bin)
	if err != nil {
		return err
	}

	var stderrBuf bytes.Buffer
	m.cmd = exec.Command(argv[0], argv[1:]...)
	m.cmd.Stderr = &stderrBuf
	m.exited = make(chan struct{})
	if err := m.cmd.Start(); err != nil {
		return fmt.Errorf("headroom: start %q: %w", argv[0], err)
	}
	go func() {
		m.waitErr = m.cmd.Wait()
		close(m.exited)
	}()

	return m.waitReady(ctx, &stderrBuf)
}

// waitReady polls /livez until healthy or a terminal condition is reached.
func (m *Manager) waitReady(ctx context.Context, stderrBuf *bytes.Buffer) error {
	deadline := time.Now().Add(m.readyTimeout)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		if m.Healthy() {
			return nil
		}
		select {
		case <-m.exited:
			// cmd.Wait() has returned, so stderr copying is complete and
			// m.waitErr is safely readable (close happens-after the write).
			stderr := strings.TrimSpace(stderrBuf.String())
			if stderr != "" {
				return fmt.Errorf("headroom exited before becoming healthy: %s", stderr)
			}
			if m.waitErr != nil {
				return fmt.Errorf("headroom exited before becoming healthy: %w", m.waitErr)
			}
			return fmt.Errorf("headroom exited before becoming healthy")
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if time.Now().After(deadline) {
				return fmt.Errorf("headroom did not become healthy within %s", m.readyTimeout)
			}
		}
	}
}

// Healthy reports whether GET /livez returns a 2xx response.
func (m *Manager) Healthy() bool {
	req, err := http.NewRequest(http.MethodGet, m.BaseURL()+healthPath, http.NoBody)
	if err != nil {
		return false
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// Stop terminates the headroom process: SIGTERM first, SIGKILL after stopGrace.
// Safe to call repeatedly, before Start, after Start failed, or after the
// process exited on its own — m.exited is closed (not consumed), so none of
// these block.
func (m *Manager) Stop() {
	if m.cmd == nil || m.cmd.Process == nil {
		return
	}
	select {
	case <-m.exited:
		return // already exited (natural exit or a prior Stop)
	default:
	}
	_ = m.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-m.exited:
	case <-time.After(stopGrace):
		_ = m.cmd.Process.Kill()
		<-m.exited
	}
}

// splitCommand splits a launch command into argv, expanding a leading "~" or
// "$HOME" on the program path so operators can write "~/venv/bin/headroom ...".
func splitCommand(cmd string) ([]string, error) {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return nil, fmt.Errorf("headroom: bin is empty")
	}
	prog, err := expandHome(fields[0])
	if err != nil {
		return nil, err
	}
	fields[0] = prog
	return fields, nil
}

// expandHome replaces a leading "~/" or "$HOME/" (and bare "~" / "$HOME") in p
// with the user's home directory.
func expandHome(p string) (string, error) {
	if p != "~" && p != "$HOME" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, "$HOME/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("headroom: expand home in %q: %w", p, err)
	}
	switch {
	case p == "~" || p == "$HOME":
		return home, nil
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:]), nil
	default: // "$HOME/"
		return filepath.Join(home, p[len("$HOME/"):]), nil
	}
}
