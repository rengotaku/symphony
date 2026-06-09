package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"symphony/internal/config"
	"symphony/internal/daemonsock"
	"symphony/internal/eventlog"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/static"
)

// Run starts the web server with graceful shutdown driven by ctx
// cancellation. Blocks until the server exits.
//
// docsFS is the fs.FS for the embedded docs/ directory. Pass nil to disable
// the docs API (used in tests and environments where docs are unavailable).
//
// Returns the first error from ListenAndServe / Shutdown, or nil on a clean
// shutdown.
func Run(ctx context.Context, cfg *config.WebConfig, docsFS fs.FS) error {
	if err := validateAddr(cfg.Addr); err != nil {
		return err
	}

	api, err := openMetricsAPI(ctx)
	if err != nil {
		return err
	}
	defer api.close()

	runsAPI, err := openRunsAPI(api.store)
	if err != nil {
		return err
	}

	worktreesAPI, err := openWorktreesAPI(api.store)
	if err != nil {
		return err
	}

	worktreesGCAPI := openWorktreesGCAPI(api.store)

	// #382: open the jsonl event log for read. A missing root is not an
	// error — the daemon may not have written any events yet, and the
	// reader falls back to SQLite for legacy queries.
	eventLog, err := openWebEventLog()
	if err != nil {
		slog.WarnContext(ctx, "eventlog read disabled (continuing with sqlite-only)", "err", err)
		eventLog = nil
	}
	defer func() { _ = eventLog.Close() }()

	issuesAPI, err := openIssuesAPI(api.store, eventLog)
	if err != nil {
		return err
	}

	sysEventsAPI := &SysEventsAPI{Store: api.store, Log: eventLog}
	detectionEventsAPI := &DetectionEventsAPI{Store: api.store}
	githubAPICallsAPI := &GitHubAPICallsAPI{Store: api.store}
	journalAPI := &JournalAPI{Reader: &JournalctlReader{}}

	contextDocsAPI, err := openContextDocsAPI()
	if err != nil {
		return err
	}

	var docsAPI *DocsAPI
	if docsFS != nil {
		docsAPI = &DocsAPI{FS: docsFS}
	}

	configAPI, err := newConfigAPI()
	if err != nil {
		slog.WarnContext(ctx, "config api disabled (config path unavailable)", "err", err)
		configAPI = nil
	}

	projectsAdminAPI, err := openProjectsAdminAPI(ctx)
	if err != nil {
		slog.WarnContext(ctx, "projects admin api disabled (config unavailable or token not set)", "err", err)
		projectsAdminAPI = nil
	}

	srv := &http.Server{
		Addr: cfg.Addr,
		// WriteTimeout deliberately omitted from this handler chain: the
		// /api/worktrees/clone path runs `git clone` synchronously
		// (#100 decision a + e: no timeout, cancel via AbortController),
		// which can outlive cfg.WriteTimeout's default 10s for a fresh
		// large repo. The cfg.ReadTimeout / cfg.IdleTimeout still apply.
		Handler:     Routes(static.Handler(), api.api, runsAPI, worktreesAPI, issuesAPI, sysEventsAPI, contextDocsAPI, detectionEventsAPI, githubAPICallsAPI, configAPI, journalAPI, docsAPI, worktreesGCAPI, projectsAdminAPI),
		ReadTimeout: cfg.ReadTimeout,
		IdleTimeout: cfg.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "symphony web listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// metricsResources is the lifecycle wrapper for the read-only metrics DB
// handle and the API struct. We own Close here so server.Run can defer
// cleanup in one line regardless of whether the DB existed at startup.
type metricsResources struct {
	api   *MetricsAPI
	store *metrics.Store // may be nil when the DB file does not exist yet
}

func (m *metricsResources) close() {
	if m == nil || m.store == nil {
		return
	}
	_ = m.store.Close()
}

// openMetricsAPI resolves the standard ~/.config/symphony paths and opens
// metrics.db in read-only mode. A missing DB is not an error — the API will
// serve empty responses (DoD #7) until the daemon writes the first row.
//
// Note: this hard-codes the path under $HOME. Moving the data root to
// SYMPHONY_HOME or similar is tracked separately; doing it here would
// expand #7's scope into config plumbing.
func openMetricsAPI(ctx context.Context) (*metricsResources, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	dbPath := filepath.Join(home, ".config", "symphony", "metrics.db")
	logsDir := filepath.Join(home, ".config", "symphony", "logs")

	store, err := metrics.OpenReadOnly(dbPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			slog.InfoContext(ctx, "metrics db not present; API will return empty data until daemon writes", "path", dbPath)
			return &metricsResources{api: &MetricsAPI{Store: nil, LogsDir: logsDir}}, nil
		}
		return nil, fmt.Errorf("open metrics db: %w", err)
	}
	return &metricsResources{
		api:   &MetricsAPI{Store: store, LogsDir: logsDir},
		store: store,
	}, nil
}

// openRunsAPI resolves the standard ~/.config/symphony paths used by the
// run-listing and live-log endpoints. The directories may not exist yet
// (the daemon creates them on first run); list/heartbeat handlers treat
// the absence as "no runs" rather than 500.
func openRunsAPI(store *metrics.Store) (*RunsAPI, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	base := filepath.Join(home, ".config", "symphony")
	return &RunsAPI{
		RunDir:  filepath.Join(base, "run"),
		LogsDir: filepath.Join(base, "logs"),
		Metrics: store, // nil when metrics.db does not exist yet
	}, nil
}

// openContextDocsAPI resolves the home directory and wires the context doc
// viewer endpoints (#287). The home directory must be resolvable at startup;
// missing context doc directories are not an error — the handlers return
// exists=false for directories that haven't been generated yet.
func openContextDocsAPI() (*ContextDocsAPI, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir for context docs: %w", err)
	}
	return &ContextDocsAPI{Home: home}, nil
}

// openIssuesAPI wires the Issues HTTP surface (#154 / #165). The store
// may be nil before the daemon has written any bot_threads row; the
// handlers return empty arrays in that case so a fresh install renders
// cleanly. Worktree enumeration is now table-backed (#274), so no
// workspace dir is required here.
//
// #382: log is the jsonl event log handle, used for the per-issue timeline
// reads. nil log means "fall back to SQLite" — the migration window keeps
// both stores live so neither side breaks while the other catches up.
func openIssuesAPI(store *metrics.Store, log *eventlog.Log) (*IssuesAPI, error) {
	if store == nil {
		return &IssuesAPI{Store: nil, Log: log}, nil
	}
	return &IssuesAPI{Store: store, Log: log}, nil
}

// openWebEventLog opens the read-side jsonl event log for the web
// server. Returns nil log when the directory does not exist yet (fresh
// install).
func openWebEventLog() (*eventlog.Log, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	root := eventlog.LogsRoot(home)
	// Allow the dir to not exist yet — the daemon creates it on first
	// event. NewLog itself only fails on a missing root parameter; the
	// per-category dirs are lazy.
	return eventlog.NewLog(root)
}

// openWorktreesGCAPI wires the GC read endpoints. The web process opens the DB
// read-only, so Scanner is always nil here — the scan endpoint returns
// ok=true,triggered=false. A nil store means the daemon has not yet written
// any rows; handlers return empty data.
// WorkspaceDir is wired so the remove-all endpoint can validate and delete paths.
func openWorktreesGCAPI(store *metrics.Store) *WorktreesGCAPI {
	home, err := os.UserHomeDir()
	if err != nil {
		return &WorktreesGCAPI{Store: store, Scanner: nil}
	}
	return &WorktreesGCAPI{
		Store:        store,
		Scanner:      nil,
		WorkspaceDir: config.LoadWorkspaceDir(home),
	}
}

// openWorktreesAPI wires the worktree HTTP surface (#100). The token
// source is the daemon socket — the same well-known unix path
// `~/.config/symphony/daemon.sock` that `symphony clone` already uses.
// We do NOT fail server startup when the daemon is absent: TokenSource
// degrades to ("", nil) on a missing socket, and public-repo clones
// keep working under ambient git auth (mirrors resolveCLIToken's
// semantics). Credentials never come from HTTP request bodies (#100
// "やってはいけないこと" 1).
func openWorktreesAPI(store *metrics.Store) (*WorktreesAPI, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	workspaceDir := config.LoadWorkspaceDir(home)
	api := NewWorktreesAPI(workspaceDir, daemonSocketTokenSource())
	api.Store = store
	api.IssueLinks = store
	return api, nil
}

// daemonSocketTokenSource returns a TokenSource that dials the daemon
// socket on each request. We re-dial per request instead of caching:
// the daemon mints tokens with at least 10 min TTL, but the web process
// can outlive a daemon restart and a cached source would hand out
// stale tokens that fail mid-clone. Per-request dialing also means the
// function is naturally context-aware — the request's AbortController
// propagates to the unix socket Dial.
func daemonSocketTokenSource() TokenSource {
	return func(ctx context.Context) (string, error) {
		sockPath, err := daemonsock.DefaultSocketPath()
		if err != nil {
			return "", fmt.Errorf("resolve socket path: %w", err)
		}
		tok, err := daemonsock.FetchToken(ctx, sockPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Daemon not running → degrade to ambient git auth,
				// same as CLI behavior. Public repos still work.
				return "", nil
			}
			return "", err
		}
		return tok, nil
	}
}

// newConfigAPI constructs a ConfigAPI wired to the canonical config.toml path.
// It also wires up the ConfigProjectsAPI for POST /api/config/projects.
func newConfigAPI() (*ConfigAPI, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir for config api: %w", err)
	}
	configPath := filepath.Join(home, ".config", "symphony", "config.toml")
	return &ConfigAPI{
		ConfigPath: configPath,
		Projects: &ConfigProjectsAPI{
			ConfigPath: configPath,
		},
	}, nil
}

// openProjectsAdminAPI creates a ProjectsAdminAPI backed by the classic token
// from the daemon config. Returns an error (and the caller sets the API to nil)
// when the config is unreadable or the token is not set.
func openProjectsAdminAPI(ctx context.Context) (*ProjectsAdminAPI, error) {
	cfg, err := config.LoadRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	token := cfg.GetString("gh_classic_token")
	if token == "" {
		return nil, fmt.Errorf("gh_classic_token not configured")
	}
	return &ProjectsAdminAPI{
		Client:    projects.NewClient(token),
		ProjectID: config.ProjectID,
		FieldID:   config.StatusFieldID,
	}, nil
}

// validateAddr rejects non-loopback bind addresses. Issue #6 "やってはいけ
// ないこと" #1 forbids 0.0.0.0 / external IPs; this check enforces the rule
// at the entry point so an operator typo cannot accidentally expose the UI.
// Empty host (e.g. ":7117") is also rejected — it binds all interfaces and
// is equivalent to 0.0.0.0.
func validateAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --addr %q: %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("--addr %q binds all interfaces; bind to 127.0.0.1 or localhost (#6 localhost-only)", addr)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("--addr host %q is not a valid IP or 'localhost'", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("--addr host %q is not a loopback address (#6 localhost-only; 0.0.0.0 and external IPs are forbidden)", strings.TrimSpace(host))
	}
	return nil
}
