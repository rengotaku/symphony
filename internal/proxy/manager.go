package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"symphony/etc"
)

const ProxyHost = "127.0.0.1"

type confData struct {
	Port       string
	LogFile    string
	FilterFile string
	// AllowAll renders tinyproxy.conf without the Filter directive and
	// with FilterDefaultDeny No, so every CONNECT request is forwarded.
	// Mirrors Options.AllowAll; the bot path (#79) flips this on to log
	// accessed FQDNs without enforcing an allow-list yet.
	AllowAll bool
}

// Options configures a Manager instance.
type Options struct {
	// Port is the listen port. Empty or "0" → allocate an ephemeral port.
	Port string
	// LogPath is the absolute path for tinyproxy's LogFile.
	// Empty → defaults to <logDir>/proxy.log (legacy behavior).
	LogPath string
	// AllowAll disables the allow-list and lets every CONNECT through.
	// Callers should still pass a unique LogPath so the resulting tinyproxy
	// access log can be mined later via ParseAllowedDomains. The bot path
	// (#79) sets this true while the operator builds an allow-list from
	// real traffic; the coding path (runner.Run) leaves it false.
	AllowAll bool
	// Kind labels the run that owns this proxy ("flow" for the coding
	// daemon, "bot" for @symphony Q&A). It is recorded in the sidecar
	// <stem>.run.json so /api/runs can surface bot runs in the same
	// Active Runs list as flow runs (#74). Empty → sidecar treats the
	// run as "flow" for backward compatibility.
	Kind string
	// RunLogPath is the symphony run log path (not the tinyproxy access
	// log). Stored in the sidecar so /api/runs can locate the run's log
	// even when it lives outside <LogsDir>/<run_id>.log (the bot path
	// puts logs under <LogsDir>/bot/<run_id>.log). Empty → sidecar
	// omits the field and /api/runs falls back to the legacy convention.
	RunLogPath string
	// Input is the full prompt text passed to Claude at run start (#703).
	// Stored in the sidecar so /api/runs/:id/input can surface it in the
	// web UI. Empty → sidecar omits the field.
	Input string
}

// Manager manages the tinyproxy process lifecycle.
type Manager struct {
	port        string
	runDir      string
	logDir      string
	logPath     string
	confFile    string
	filterFile  string
	sidecarFile string
	kind        string
	runLogPath  string
	input       string
	allowAll    bool
	cmd         *exec.Cmd
	exitCh      chan error // receives cmd.Wait() result; set in Start
}

// New creates a Manager rooted at ~/.config/symphony/.
// Per-item callers should pass Options{Port: "", LogPath: "<logDir>/<id>-<ts>-proxy.log"}
// to get an isolated tinyproxy instance with its own ephemeral port and log file.
func New(opts Options) (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("get home dir: %w", err)
	}
	base := filepath.Join(home, ".config", "symphony")
	m := &Manager{
		port:       opts.Port,
		runDir:     filepath.Join(base, "run"),
		logDir:     filepath.Join(base, "logs"),
		allowAll:   opts.AllowAll,
		kind:       opts.Kind,
		runLogPath: opts.RunLogPath,
		input:      opts.Input,
	}
	if opts.LogPath != "" {
		m.logPath = opts.LogPath
	} else {
		m.logPath = filepath.Join(m.logDir, "proxy.log")
	}
	stem := stemForLog(m.logPath)
	m.confFile = filepath.Join(m.runDir, stem+".conf")
	m.filterFile = filepath.Join(m.runDir, stem+".filter")
	m.sidecarFile = filepath.Join(m.runDir, stem+".run.json")
	return m, nil
}

// stemForLog derives a per-instance file stem from a log path so that conf/filter
// files don't collide between concurrent Manager instances.
//
//	/.../logs/PVTI_xxx-1730-proxy.log → "PVTI_xxx-1730"
//	/.../logs/proxy.log               → "tinyproxy"
func stemForLog(logPath string) string {
	base := filepath.Base(logPath)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	base = strings.TrimSuffix(base, "-proxy")
	if base == "" || base == "proxy" {
		return "tinyproxy"
	}
	return base
}

// Port returns the actual port the tinyproxy process is listening on.
// Set after Start; "" if Start has not been called.
func (m *Manager) Port() string { return m.port }

// LogPath returns the absolute path of tinyproxy's log file.
func (m *Manager) LogPath() string { return m.logPath }

// Start generates tinyproxy config from the allow list and starts the process.
// ctx is used only to bound the readiness wait; it does not terminate the process.
func (m *Manager) Start(ctx context.Context, hosts []string) error {
	for _, d := range []string{m.runDir, m.logDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(m.logPath), 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(m.logPath), err)
	}

	// AllowAll renders a config without a Filter directive, so the filter
	// file is never read by tinyproxy; skip writing it to avoid leaving
	// confusing empty filter files next to the bot proxy log.
	if !m.allowAll {
		if err := writeFilter(m.filterFile, hosts); err != nil {
			return err
		}
	}

	if m.port == "" || m.port == "0" {
		port, err := allocatePort()
		if err != nil {
			return fmt.Errorf("allocate ephemeral port: %w", err)
		}
		m.port = port
	} else if err := checkPortFree(ProxyHost, m.port); err != nil {
		return err
	}

	if err := writeConf(m.confFile, confData{Port: m.port, LogFile: m.logPath, FilterFile: m.filterFile, AllowAll: m.allowAll}); err != nil {
		return err
	}

	// /api/runs reads <stem>.run.json to surface bot runs in Active Runs
	// (#74). It is written even when kind/runLogPath are empty so that
	// scanActiveRuns can rely on a single discovery path; the legacy
	// fallback in /api/runs only kicks in for .conf files left behind by
	// previous symphony versions that did not write a sidecar.
	if err := writeRunSidecar(m.sidecarFile, runSidecar{Kind: m.kind, LogPath: m.runLogPath, Input: m.input}); err != nil {
		return err
	}

	var stderrBuf bytes.Buffer
	// -d: run in foreground (don't daemonize); avoids the "Daemonize" config directive
	// which is not supported by all tinyproxy versions.
	m.cmd = exec.Command("tinyproxy", "-d", "-c", m.confFile)
	m.cmd.Stderr = &stderrBuf
	m.exitCh = make(chan error, 1)
	if err := m.cmd.Start(); err != nil {
		return fmt.Errorf("start tinyproxy: %w", err)
	}
	go func() { m.exitCh <- m.cmd.Wait() }()
	return m.waitReady(ctx, m.exitCh, &stderrBuf, 5*time.Second)
}

// Stop terminates the tinyproxy process: SIGTERM first, SIGKILL after 3 s.
// Safe to call even if Start failed or the process already exited.
func (m *Manager) Stop() {
	if m.cmd == nil || m.cmd.Process == nil {
		return
	}
	_ = m.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-m.exitCh:
	case <-time.After(3 * time.Second):
		_ = m.cmd.Process.Kill()
		<-m.exitCh
	}
}

// EnvVars returns environment variables that route sandbox traffic through the proxy.
func (m *Manager) EnvVars() []string {
	addr := fmt.Sprintf("http://%s:%s", ProxyHost, m.port)
	return []string{
		"HTTP_PROXY=" + addr,
		"HTTPS_PROXY=" + addr,
		"NO_PROXY=localhost,127.0.0.1",
	}
}

// writeFilter writes FQDNs as anchored extended-regex patterns to path.
// Dots are escaped so that foo.bar matches exactly foo.bar and not fooXbar.
func writeFilter(path string, hosts []string) error {
	var sb strings.Builder
	for _, h := range hosts {
		escaped := strings.ReplaceAll(h, ".", `\.`)
		fmt.Fprintf(&sb, "^%s\n", escaped)
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		return fmt.Errorf("write filter: %w", err)
	}
	return nil
}

// runSidecar is the per-run JSON written next to <stem>.conf so the web
// API can join a proxy's tinyproxy conf back to the symphony run it
// belongs to without scanning every log directory. Fields are omitted
// when empty so an old .run.json without a Kind still round-trips
// through json.Unmarshal as kind="" (which /api/runs reads as "flow").
type runSidecar struct {
	Kind    string `json:"kind,omitempty"`
	LogPath string `json:"log_path,omitempty"`
	Input   string `json:"input,omitempty"`
}

func writeRunSidecar(path string, data runSidecar) error {
	body, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal run sidecar: %w", err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("write run sidecar: %w", err)
	}
	return nil
}

// writeConf renders tinyproxy.conf.tmpl with data and writes it to path.
func writeConf(path string, data confData) error {
	tmpl, err := template.New("conf").Parse(etc.TinyproxyConfTemplate)
	if err != nil {
		return fmt.Errorf("parse template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return fmt.Errorf("execute template: %w", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write conf: %w", err)
	}
	return nil
}

// allocatePort returns a free TCP port on ProxyHost by binding ":0" and releasing it.
// There is a small race window between release and tinyproxy claiming the port,
// but the kernel won't immediately re-issue it.
func allocatePort() (string, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(ProxyHost, "0"))
	if err != nil {
		return "", err
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	return port, nil
}

// checkPortFree returns an error if the TCP port is already in use.
func checkPortFree(host, port string) error {
	l, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return fmt.Errorf("port %s:%s already in use — stop the conflicting process before starting symphony: %w", host, port, err)
	}
	_ = l.Close()
	return nil
}

func (m *Manager) waitReady(ctx context.Context, exitCh <-chan error, stderrBuf *bytes.Buffer, timeout time.Duration) error {
	addr := net.JoinHostPort(ProxyHost, m.port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case err := <-exitCh:
			stderr := strings.TrimSpace(stderrBuf.String())
			if stderr != "" {
				return fmt.Errorf("tinyproxy exited unexpectedly: %s", stderr)
			}
			if err != nil {
				return fmt.Errorf("tinyproxy exited unexpectedly: %w", err)
			}
			return fmt.Errorf("tinyproxy exited unexpectedly")
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("tinyproxy did not start within %s", timeout)
}
