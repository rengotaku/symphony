package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/proxy"
	"symphony/internal/runner"
	"symphony/internal/runner/sandboxauth"
	"symphony/internal/sysevent"
)

// WorktreeResolver is the pool-package-local view of the bot.WorktreeResolver
// interface: given a pool Key it returns the absolute host path of the
// worktree the long-running claude process should chdir into. Pool callers
// inject an adapter at the cmd/daemon.go layer so the pool package does not
// import the bot package (avoiding the import cycle bot → pool → bot).
type WorktreeResolver interface {
	Resolve(ctx context.Context, key Key) (worktreePath string, err error)
}

// InstallationTokenMint mints a fresh GitHub App installation token for
// pool spawn. The bwrap sandbox bakes the returned token into --setenv
// GH_TOKEN at exec time; the token cannot be refreshed in-place inside the
// long-running process, so the pool relies on ManagerConfig.MaxProcessAge
// to retire the process before the token expires. The mint TTL floor is
// the responsibility of the implementation (production wires the standard
// botInstallTokenMinTTL=10m via the bot.InstallationTokenSource adapter).
type InstallationTokenMint interface {
	Token(ctx context.Context) (string, error)
}

// BwrapSpawnerConfig groups the deps BwrapSpawner needs at construction.
// All required (no defaults beyond ProcessLogDir / GitAuthorName empty =
// fall back to worktree identity).
type BwrapSpawnerConfig struct {
	// Cfg is the loaded symphony config. Required: BuildWorkSandboxConfig
	// reads Sandbox / Runner sub-trees, and ResolveModel needs cfg.GetStringMap("bot.models").
	Cfg *config.Config

	// Home is the host's $HOME. Required.
	Home string

	// Worktrees resolves the (owner, repo, issue, phase) Key to a worktree
	// path. Required.
	Worktrees WorktreeResolver

	// TokenSource mints a fresh GH App installation token at Spawn. Required.
	TokenSource InstallationTokenMint

	// GitAuthorName / GitAuthorEmail set GIT_AUTHOR_* / GIT_COMMITTER_*
	// inside the sandbox so commits are attributed to the bot identity. Both
	// empty means "fall back to worktree git config" (same behavior as the
	// existing bot path with an unset BotName).
	GitAuthorName  string
	GitAuthorEmail string

	// ProcessLogDir is the directory under which per-process stderr and
	// events.jsonl land. Empty → defaults to
	// <Home>/.config/symphony/logs/pool. Created on demand.
	ProcessLogDir string

	// MaxProcessAge is the maximum wall-clock lifetime of a single pool
	// process (mirrors ManagerConfig.MaxProcessAge). When > 0 it drives
	// the spawn-time OAuth refresh margin so the access token is guaranteed
	// to outlive the process. 0 disables the spawn-time refresh guard.
	MaxProcessAge time.Duration

	// OAuthRefreshInterval, when > 0, starts a host-side goroutine that
	// calls EnsureOAuthForPool at the given interval for the lifetime of
	// the pool process. This keeps host credentials fresh between pool
	// rotations so the next spawn always finds a valid token. The current
	// sandbox's bind-mounted credentials are frozen at exec time and are
	// unaffected; the guard serves future spawns only.
	// 0 disables the periodic ticker.
	OAuthRefreshInterval time.Duration

	// SysEvents, when non-nil, receives a pool.spawn.died_early event when
	// a spawned process exits with non-zero exit code within 1 second of
	// start. The event payload includes the exit code, elapsed ms, and the
	// last 50 lines / 8 KB of stderr (redacted for host paths and tokens)
	// so operators can diagnose bwrap mount failures via System Log without
	// tailing the per-pool log file. nil disables the event.
	SysEvents *sysevent.Recorder

	// Headroom gates ANTHROPIC_BASE_URL injection for pool processes (#629).
	// nil (the disabled default) or unhealthy → no injection → claude reaches
	// api.anthropic.com directly as before. Healthy → pool model calls route
	// through the headroom proxy. Pool processes are long-lived; the URL is
	// gated once at spawn time.
	Headroom runner.HeadroomProvider
}

// BwrapSpawner is the production Spawner: it launches one long-running
// bwrap+claude per pool Key in stream-json bidirectional mode. Per-process
// it also brings up its own tinyproxy (so access logs grep cleanly by pool
// key) and a placeholder context file (the prompt is delivered per-turn via
// streamSession.Send; the sandbox-mandatory ContextFile bind is an empty
// tmpfile here — see #231 design comment, choice (3I)).
type BwrapSpawner struct {
	cfg BwrapSpawnerConfig
}

// NewBwrapSpawner validates the supplied config and returns a Spawner.
// Returns an error rather than panicking so cmd/daemon.go startup fails
// loudly when a required dep is missing.
func NewBwrapSpawner(cfg BwrapSpawnerConfig) (*BwrapSpawner, error) {
	if cfg.Cfg == nil {
		return nil, errors.New("pool bwrap spawner: cfg is nil")
	}
	if cfg.Home == "" {
		return nil, errors.New("pool bwrap spawner: home is empty")
	}
	if cfg.Worktrees == nil {
		return nil, errors.New("pool bwrap spawner: worktrees resolver is nil")
	}
	if cfg.TokenSource == nil {
		return nil, errors.New("pool bwrap spawner: token source is nil")
	}
	if cfg.ProcessLogDir == "" {
		cfg.ProcessLogDir = filepath.Join(cfg.Home, ".config", "symphony", "logs", "pool")
	}
	return &BwrapSpawner{cfg: cfg}, nil
}

// modelForKey returns the Claude model ID that Spawn will pass to
// `claude -p --model` for the given pool key. Extracted as a method so the
// phase → cfg-field wiring is unit-testable without going through bwrap or
// the worktree resolver (#364).
func (s *BwrapSpawner) modelForKey(key Key) (string, error) {
	return runner.ResolvePoolPhaseModel(s.cfg.Cfg, key.Phase.String())
}

// Spawn implements pool.Spawner. The returned Process is a long-running
// bwrap+claude wrapped in pool.claudeProcess plus per-pool cleanup
// (proxy.Stop, context file remove, log file close).
//
// hints.PrimingPrompt (#646) is folded into --append-system-prompt at exec
// time so the new process holds prior thread context from turn 1 without
// having to re-fetch from GitHub on every mention. Empty string means "no
// priming" — identical to pre-#646 behavior.
func (s *BwrapSpawner) Spawn(ctx context.Context, key Key, hints SpawnHints) (Process, error) {
	worktreePath, err := s.cfg.Worktrees.Resolve(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree for %s: %w", key, err)
	}

	// Refresh OAuth credentials on the host before starting bwrap so the
	// access token mounted read-only into the sandbox remains valid for the
	// full pool process lifetime (MaxProcessAge). The coding path performs
	// the same guard; this closes the analogous gap on the pool path.
	// See #280 for the full race description.
	if s.cfg.MaxProcessAge > 0 {
		if err := runner.EnsureOAuthForPool(ctx, s.cfg.Home, s.cfg.MaxProcessAge); err != nil {
			return nil, fmt.Errorf("pool spawn %s: oauth refresh: %w", key, err)
		}
	}

	// Pre-create claude's per-cwd JSONL directory with chmod 700 so other
	// users on the host cannot read this user's transcripts. The encoding
	// (replace '/' and '.' with '-' under ~/.claude/projects/) is the
	// convention claude code uses; bot.ClaudeProjectsDir and the
	// runner-internal helper duplicate the same one-liner to keep the
	// three packages decoupled — see #114 for the '.' replacement rationale.
	projectsDir := claudeProjectsDirFor(s.cfg.Home, worktreePath)
	if err := os.MkdirAll(projectsDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir claude projects dir %s: %w", projectsDir, err)
	}

	token, err := s.cfg.TokenSource.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("mint installation token for %s: %w", key, err)
	}
	if token == "" {
		return nil, fmt.Errorf("pool spawn %s: installation token mint returned empty string", key)
	}
	// #264: prefer the long-lived Fine-grained PAT for the pool process's
	// sandbox GH_TOKEN when configured. The pool process can outlive the
	// installation token's ~1h TTL by design (`pool_max_process_age_min`
	// =50m). See runner.SelectSandboxGHToken for the rationale.
	token = runner.SelectSandboxGHToken(s.cfg.Cfg, token)

	// #278: pre-flight — verify PAT push scope before spawning a long-running
	// pool process. Only active when SYMPHONY_SANDBOX_BOT_PAT is set.
	if err := sandboxauth.VerifyPushScope(ctx, s.cfg.Cfg.GetString("bot.sandbox_pat"), key.Owner, key.Repo); err != nil {
		slog.ErrorContext(ctx, "sandbox PAT scope insufficient",
			"key", key, "required_scope", "contents:write", "error", err)
		return nil, fmt.Errorf("sandbox PAT push scope pre-flight for %s: %w", key, err)
	}

	if err := os.MkdirAll(s.cfg.ProcessLogDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir process log dir %s: %w", s.cfg.ProcessLogDir, err)
	}

	stem := poolLogStem(key)

	// Per-pool tinyproxy. Started here so each pool's access log can be
	// post-mortemed independently (1:1 pool ↔ proxy.log mapping per #231
	// design choice (1a)).
	proxyLogPath := filepath.Join(s.cfg.ProcessLogDir, stem+"-proxy.log")
	stderrLogPath := filepath.Join(s.cfg.ProcessLogDir, stem+".log")
	eventsLogPath := filepath.Join(s.cfg.ProcessLogDir, stem+"-events.jsonl")

	pm, err := proxy.New(proxy.Options{
		LogPath:    proxyLogPath,
		AllowAll:   true,
		Kind:       "pool",
		RunLogPath: stderrLogPath,
	})
	if err != nil {
		return nil, fmt.Errorf("pool proxy new for %s: %w", key, err)
	}
	if err := pm.Start(ctx, proxy.AllowAllList()); err != nil {
		return nil, fmt.Errorf("pool proxy start for %s: %w", key, err)
	}
	// From here on, on any error path we must Stop the proxy before returning.
	cleanupProxy := func() { pm.Stop() }

	// Empty placeholder context file (#231 design choice (3I)). The bwrap
	// sandbox requires a ContextFile ro-bind; pool turns deliver the actual
	// prompt via streamSession.Send so this file's content stays empty for
	// the lifetime of the process.
	ctxFile, err := os.CreateTemp("", "symphony-pool-context-*.md")
	if err != nil {
		cleanupProxy()
		return nil, fmt.Errorf("create pool context placeholder: %w", err)
	}
	ctxFilePath := ctxFile.Name()
	_ = ctxFile.Close()
	cleanupCtx := func() { _ = os.Remove(ctxFilePath) }

	// Pre-create the events.jsonl so log-event.sh writes here instead of
	// $PWD/.symphony-events.jsonl (#86 / #201).
	if err := os.WriteFile(eventsLogPath, nil, 0o600); err != nil {
		cleanupCtx()
		cleanupProxy()
		return nil, fmt.Errorf("create pool events log: %w", err)
	}

	stderrFile, err := os.Create(stderrLogPath)
	if err != nil {
		cleanupCtx()
		cleanupProxy()
		return nil, fmt.Errorf("create pool stderr log: %w", err)
	}

	sbCfg := runner.BuildWorkSandboxConfig(runner.WorkSandboxInputs{
		Cfg:               s.cfg.Cfg,
		Home:              s.cfg.Home,
		WorktreePath:      worktreePath,
		SandboxGHToken:    token,
		ProxyEnvVars:      pm.EnvVars(),
		HeadroomBaseURL:   runner.HeadroomBaseURL(s.cfg.Headroom),
		ContextFile:       ctxFilePath,
		ClaudeProjectsDir: projectsDir,
		EventsLogPath:     eventsLogPath,
		// Salvage OFF for pool (#231 design choice (4B)): the salvage
		// signal is per-turn, but bwrap freezes mount layout at exec.
		// The pool's safety net is the #221 fallback path, not salvage.
		ActionLogPath:    "",
		NoActionFlagPath: "",
		GitAuthorName:    s.cfg.GitAuthorName,
		GitAuthorEmail:   s.cfg.GitAuthorEmail,
	})

	bwrapArgs, err := runner.BuildBwrapArgs(sbCfg)
	if err != nil {
		_ = stderrFile.Close()
		cleanupCtx()
		cleanupProxy()
		return nil, fmt.Errorf("build bwrap args for %s: %w", key, err)
	}

	// Fresh session UUID per pool spawn. The pool path never resumes (each
	// MaxProcessAge cycle gets a clean transcript on disk); the #221
	// fallback path uses its own --resume semantics on the dispatcher side
	// of the FallbackFunc closure.
	sessionID := uuid.NewString()
	resolvedModel, err := s.modelForKey(key)
	if err != nil {
		_ = stderrFile.Close()
		cleanupCtx()
		cleanupProxy()
		return nil, fmt.Errorf("resolve model for %s: %w", key, err)
	}

	bwrapArgs = append(bwrapArgs, "--",
		"claude", "-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	)
	bwrapArgs = append(bwrapArgs, runner.ClaudePermissionArgs("")...) // pool: always bypassPermissions (#624)
	bwrapArgs = append(bwrapArgs,
		"--model", resolvedModel,
		"--session-id", sessionID,
		"--append-system-prompt", runner.BuildAppendSystemPrompt(hints.PrimingPrompt),
	)

	cmd := exec.Command("bwrap", bwrapArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderrFile

	// newClaudeProcess installs stdin / stdout pipes and starts the
	// process; on success it owns the stderr closer.
	cp, err := newClaudeProcess(cmd, stderrFile, worktreePath)
	if err != nil {
		_ = stderrFile.Close()
		cleanupCtx()
		cleanupProxy()
		return nil, fmt.Errorf("start claude for %s: %w", key, err)
	}

	// Monitor the new process for a crash within earlyDeathThreshold. If it
	// dies before 1s with non-zero exit code, the goroutine reads stderrLogPath
	// and writes a pool.spawn.died_early event to sys_events so the root cause
	// (e.g. "bwrap: Can't find source path") surfaces in System Log without
	// requiring operators to tail per-pool log files.
	go watchForEarlyDeath(ctx, key, cp, stderrLogPath, s.cfg.SysEvents)

	slog.Info("pool: spawned",
		"key", key,
		"session_id", sessionID,
		"model", resolvedModel,
		"worktree", worktreePath,
		"proxy_log", proxyLogPath,
		"stderr_log", stderrLogPath,
		"events_log", eventsLogPath,
	)

	bp := &bwrapProcess{
		claudeProcess: cp,
		proxy:         pm,
		contextFile:   ctxFilePath,
	}
	if s.cfg.OAuthRefreshInterval > 0 && s.cfg.MaxProcessAge > 0 {
		bp.stopRefresh = make(chan struct{})
		bp.refreshDone = make(chan struct{})
		go bp.runOAuthRefreshTicker(s.cfg.Home, s.cfg.MaxProcessAge, s.cfg.OAuthRefreshInterval)
	}
	return bp, nil
}

// bwrapProcess wraps claudeProcess with per-spawn cleanup the base
// implementation does not know about (the proxy and the placeholder context
// file). Close runs the wrapped Close first, then performs cleanup so even
// a SIGKILL fallback releases the proxy port and removes the tmpfile.
type bwrapProcess struct {
	*claudeProcess
	proxy       *proxy.Manager
	contextFile string

	// stopRefresh / refreshDone manage the periodic OAuth ticker goroutine.
	// Both are nil when OAuthRefreshInterval was 0 at spawn time.
	stopRefresh chan struct{}
	refreshDone chan struct{}
	stopOnce    sync.Once
}

// Close shadows claudeProcess.Close to add proxy + tmpfile cleanup.
// It also stops the periodic OAuth refresh goroutine before closing the
// underlying process so the goroutine never outlives the bwrapProcess.
func (b *bwrapProcess) Close(ctx context.Context, grace time.Duration) CloseReport {
	if b.stopRefresh != nil {
		b.stopOnce.Do(func() { close(b.stopRefresh) })
		<-b.refreshDone
	}
	report := b.claudeProcess.Close(ctx, grace)
	if b.proxy != nil {
		b.proxy.Stop()
	}
	if b.contextFile != "" {
		_ = os.Remove(b.contextFile)
	}
	return report
}

// runOAuthRefreshTicker periodically calls runner.EnsureOAuthForPool so host
// credentials stay fresh between pool rotations. Errors are warn-logged and
// not fatal — the spawn-time refresh (G1) already guarantees the current
// sandbox's token is valid; this goroutine serves only future spawns.
// Exits when b.stopRefresh is closed.
func (b *bwrapProcess) runOAuthRefreshTicker(home string, maxAge, interval time.Duration) {
	defer close(b.refreshDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-b.stopRefresh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := runner.EnsureOAuthForPool(ctx, home, maxAge); err != nil {
				slog.Warn("pool: periodic oauth refresh failed", "err", err)
			} else {
				slog.Debug("pool: periodic oauth refresh succeeded")
			}
			cancel()
		}
	}
}

// claudeProjectsDirFor mirrors runner.claudeProjectsDirFor /
// bot.ClaudeProjectsDir: it returns the absolute host path of claude's
// per-cwd session directory for worktreePath. The encoding is "replace
// each '/' AND each '.' with '-' under ~/.claude/projects/" (see #114
// for the '.' replacement rationale). Duplicated here to keep
// internal/runner/pool free of internal/bot imports.
func claudeProjectsDirFor(home, worktreePath string) string {
	encoded := strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-")
	return filepath.Join(home, ".claude", "projects", encoded)
}

// poolLogStem derives a stable per-pool filesystem stem from a Key plus
// the current monotonic timestamp so concurrent pools for the same key
// (legacy + replacement during async-warm) do not collide. Keys can
// contain '/' and '#' which are not portable as filename chars; we
// replace them with '-'.
func poolLogStem(key Key) string {
	s := key.String()
	out := make([]byte, 0, len(s)+16)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.':
			out = append(out, c)
		default:
			out = append(out, '-')
		}
	}
	out = append(out, '-')
	out = append(out, []byte(fmt.Sprintf("%d", time.Now().UnixNano()))...)
	return string(out)
}
