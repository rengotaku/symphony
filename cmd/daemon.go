package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"symphony/internal/bot"
	"symphony/internal/config"
	"symphony/internal/contextdoc"
	"symphony/internal/daemonsock"
	"symphony/internal/detectionevent"
	"symphony/internal/eventlog"
	"symphony/internal/githubapi"
	"symphony/internal/headroom"
	"symphony/internal/metrics"
	"symphony/internal/observability"
	"symphony/internal/persistlog"
	"symphony/internal/projects"
	"symphony/internal/ratelimit"
	"symphony/internal/runner"
	"symphony/internal/runner/ghclient"
	"symphony/internal/runner/pool"
	"symphony/internal/runner/retry"
	"symphony/internal/runner/skillcache"
	"symphony/internal/symphony"
	"symphony/internal/sysevent"
	"symphony/internal/worktree"
	"symphony/sandbox"
)

// worktreeSnapshotInterval is how often the daemon-side
// WorktreeSnapshotter walks workspaceDir and writes a JSONL line per
// repo. Five minutes is the resolution issue #154's tasks comment
// committed to as a baseline; tighter than that is more noise than
// signal because the snapshotter only catches state, not events.
const worktreeSnapshotInterval = 5 * time.Minute

// backfillSweepInterval is how often the periodic backfill sweeper rescans
// the workspace for unrecorded issue worktrees (#563). One hour balances
// recovery latency against DB load; the minimum allowed is 30 minutes per
// the issue's "やってはいけないこと" constraint.
const backfillSweepInterval = time.Hour

// #382: housekeeper schedule for the jsonl event log. Files older than
// `eventlogGzipAfterDays` get gzip'd in place; files older than
// `eventlogRetentionDays` (counted from the file-name date) get deleted.
// The 30 / 365 split matches the existing legacy worktree-snapshots
// retention posture from #154 — a year of compressed history is small
// enough to keep on disk and rich enough to back a post-mortem.
const (
	eventlogGzipAfterDays = 30
	eventlogRetentionDays = 365
)

func daemonCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Start the polling daemon",
		Long:  "Start the polling daemon that monitors GitHub Projects v2 for Ready items and dispatches them.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// Check whether a new config is on probation and roll back if it has
			// failed to start too many times. Daemon does not notify web on rollback
			// (web handles its own independent check at its next startup).
			if err := config.CheckPendingAndMaybeRollback(ctx, nil); err != nil {
				slog.WarnContext(ctx, "daemon: rollback check failed (non-fatal)", "err", err)
			}

			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}
			metricsDir := filepath.Join(home, ".config", "symphony", "metrics")
			dbPath := filepath.Join(home, ".config", "symphony", "metrics.db")
			store, err := metrics.Open(dbPath)
			if err != nil {
				return fmt.Errorf("open metrics db: %w", err)
			}
			defer func() { _ = store.Close() }()

			// #180: detect a stale binary — if the DB schema version exceeds
			// what this binary was compiled against, the binary needs a rebuild.
			if dbVer, verErr := store.SchemaVersion(); verErr != nil {
				slog.WarnContext(ctx, "daemon: cannot read DB schema version", "err", verErr)
			} else if dbVer > metrics.BinarySchemaVersion {
				slog.WarnContext(ctx, "daemon binary may be older than DB schema; rebuild recommended",
					"binary_schema_version", metrics.BinarySchemaVersion,
					"db_schema_version", dbVer,
				)
			}

			rec := metrics.NewRecorder(metricsDir, store)

			// #382: jsonl event log lives next to metrics.db. Created up
			// front so sysevent.Recorder, bot.EventRecorder, and the
			// worktree snapshotter all share one handle.
			logsRoot := eventlog.LogsRoot(home)
			eventLog, err := eventlog.NewLog(logsRoot)
			if err != nil {
				return fmt.Errorf("open eventlog: %w", err)
			}
			defer func() { _ = eventLog.Close() }()

			// #382: one-shot SQLite → jsonl exports gated by sentinel files.
			// Best-effort: a failure logs WARN and the daemon keeps booting
			// — the legacy DB rows still satisfy reads via the (still-live)
			// SQLite tables until the next start.
			if n, mErr := eventlog.MigrateSysEvents(ctx, logsRoot, store.StateDB()); mErr != nil {
				slog.WarnContext(ctx, "daemon: sys_events jsonl export failed (non-fatal)", "err", mErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: sys_events exported to jsonl", "rows", n)
			}
			if n, mErr := eventlog.MigrateBotEvents(ctx, logsRoot, store.StateDB()); mErr != nil {
				slog.WarnContext(ctx, "daemon: bot_events jsonl export failed (non-fatal)", "err", mErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: bot_events exported to jsonl", "rows", n)
			}
			legacyWS := filepath.Join(home, ".config", "symphony", "logs", "worktree-snapshots.jsonl")
			if n, mErr := eventlog.MigrateWorktreeSnapshots(ctx, logsRoot, legacyWS); mErr != nil {
				slog.WarnContext(ctx, "daemon: worktree-snapshots split failed (non-fatal)", "err", mErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: worktree-snapshots split into daily files", "rows", n)
			}

			// #382: backfill bot_threads.last_event_at for existing rows.
			// New rows get the column populated on every Record() call; old
			// rows (created before this build) need the latest jsonl event
			// scanned in once so the Issues list ordering survives the
			// migration. Empty result is normal — first run on a fresh
			// install hits zero rows.
			if n, bErr := backfillThreadLastEventAt(ctx, store, eventLog); bErr != nil {
				slog.WarnContext(ctx, "daemon: last_event_at backfill failed (non-fatal)", "err", bErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: bot_threads.last_event_at backfilled", "rows", n)
			}

			// #169: sys_events lifecycle recorder. Mark any orphaned start rows
			// from the previous daemon run as abandoned (crash / OOM / SIGKILL).
			sysRec := sysevent.NewRecorder(store).WithEventLog(eventLog)
			// #559: wire the recorder into the worktree package so prune/remove/archive
			// operations record events for orphan-cause investigation.
			worktree.SetEventRecorder(sysRec)
			if n, aErr := eventLog.MarkAbandonedSysEvents(ctx); aErr != nil {
				slog.WarnContext(ctx, "daemon: MarkAbandonedSysEvents (jsonl) failed (non-fatal)", "err", aErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: marked abandoned sys_events from previous run", "count", n)
			}
			if n, aErr := store.MarkAbandonedSysEvents(ctx); aErr != nil {
				slog.WarnContext(ctx, "daemon: MarkAbandonedSysEvents (sqlite) failed (non-fatal)", "err", aErr)
			} else if n > 0 {
				slog.InfoContext(ctx, "daemon: marked abandoned sys_events (sqlite) from previous run", "count", n)
			}

			// #554: validate bot model aliases fail-fast before recording startup.
			// If any bot.model_* alias is absent from bot.models the daemon exits
			// without calling RecordStartup(), consistent with the GitHub App
			// credential check below (#525).
			if err := config.ValidateBotModelAliases(cfg); err != nil {
				return err
			}

			// #76 / #525: validate GitHub App config BEFORE recording startup.
			// If validation fails the daemon exits here without calling
			// RecordStartup(), preventing System Log flooding when systemd
			// Restart=on-failure triggers a crashloop on misconfigured credentials.
			//
			// #289: hcForTokenSource is constructed inside validateGitHubAppConfig
			// only to build tokenSource. All GitHub API calls use hc (NewTokenedClient)
			// so a bad cached token in the ghinstallation transport cannot cause
			// 401 fixation across the shared hc.
			hc, tokenSource, err := validateGitHubAppConfig(cfg.GitHubApp())
			if err != nil {
				return err
			}

			// #423: record daemon startup so System Log shows when the daemon
			// (re)started. Called after the abandoned-event sweep AND after config
			// validation (#525) so startup events are not recorded for crashlooping
			// daemons with invalid credentials.
			sysRec.RecordStartup(ctx, Version)

			// #111: prior runs may have left `bot_threads` rows whose
			// session_id points at a Claude JSONL that no longer exists at
			// the cwd we would compute from worktree_path (e.g. the worktree
			// base was renamed by a #102-style refactor and the physical
			// JSONL stayed behind in the old ~/.claude/projects encoded
			// dir). Walk the table once and clear stale session_id values
			// before any poller can hand them to `claude --resume`. The
			// pass is best-effort: failures log WARN and the daemon still
			// boots (a stale row at worst costs one fallback mention).
			threadStoreForHeal := bot.NewThreadStore(store.StateDB())
			healReport, healErr := bot.SelfHealSessions(ctx, threadStoreForHeal, home)
			if healErr != nil {
				slog.WarnContext(ctx, "bot session self-heal failed; continuing without it",
					"err", healErr,
				)
			} else {
				slog.InfoContext(ctx, "bot session self-heal",
					"checked", healReport.Checked,
					"invalidated", healReport.Invalidated,
				)
			}

			// #298: record GitHub API rate limit headers. The same store is
			// used as both writer (daemon) and reader (web server via the
			// github_rate_limits table) so no IPC is needed.
			client := projects.NewClientWithRateLimitSink(cfg.GetString("gh_classic_token"), store)
			state := symphony.NewState()

			// #628/#629: construct the opt-in headroom Manager once, up front, so
			// it can be wired into every claude spawn path (flow runner, pool,
			// legacy bot RunBot) for ANTHROPIC_BASE_URL gating before the
			// lifecycle goroutine starts warming it up. nil when disabled/invalid
			// — wired only when non-nil so the disabled path never injects.
			headroomMgr := buildHeadroomManager(ctx, cfg.Headroom())

			r, err := runner.NewRunner(cfg, rec, tokenSource)
			if err != nil {
				return fmt.Errorf("create runner: %w", err)
			}
			if headroomMgr != nil {
				r = r.WithHeadroom(headroomMgr)
			}
			// #89: 1 issue = 1 worktree. When a bot mention has already
			// opened a Claude session in this worktree, the flow runner
			// resumes it (with a /compact preflight if the inherited
			// context is over budget). The lookup is driven by the same
			// SQLite the bot uses; previous rows may outlive any worktree
			// that was created before a daemon restart and still describe
			// real sessions on disk.
			r = r.WithSessionLookup(newFlowSessionLookup(bot.NewThreadStore(store.StateDB())))
			r = r.WithImplSessionStore(newFlowImplSessionStore(bot.NewThreadStore(store.StateDB())))
			// #531: record runner-created worktrees to bot_issue_worktrees so
			// the Issues detail page lists them without waiting for the backfill.
			r = r.WithIssueLinkRecorder(store)

			// #178: shared rate-limit state lets the runner notify the poller of
			// warning/exceeded events so new dispatch is suppressed before
			// rate_limit_exceeded kills the running item.
			rlState := ratelimit.NewState(
				cfg.Runner().RateLimitWarningWindow,
				cfg.Runner().RateLimitWarningThreshold,
				cfg.Runner().RateLimitResetBuffer,
				cfg.Runner().RateLimitMaxWait,
			)
			r = r.WithRateLimitState(rlState)
			// #298: wire the same store so REST calls (PostComment, FetchComments)
			// also capture X-RateLimit-* headers.
			r = r.WithRateLimitSink(store)
			// #343: wire the gh CLI recorder so every `gh` invocation is stored
			// in github_api_calls for the Charts page.
			r = r.WithGhClient(ghclient.New(rec))

			// #167: surface Ready / In progress / In review / Failed
			// transitions on the Issues page timeline. The same recorder
			// is shared with the bot subsystem below; nil store yields a
			// nil recorder so the call sites stay no-op.
			eventRec := bot.NewEventRecorder(store).WithEventLog(eventLog)
			// #271: share one retry.Scheduler between the poller (auto-retry
			// of Failed items) and the bot dispatcher (`/retry` slash
			// command). Without this the bot path could not see the same
			// per-item attempt quota the poller enforces.
			retrySched := retry.NewScheduler(store, cfg.Runner().Retry).
				WithResetBuffer(cfg.Runner().RateLimitResetBuffer)
			slog.InfoContext(ctx, "retry scheduler enabled",
				"max_attempts", cfg.Runner().Retry.MaxAttempts,
				"window_secs", cfg.Runner().Retry.WindowSecs,
				"max_per_window", cfg.Runner().Retry.MaxPerWindow,
			)
			// #533: Wire failed-reset handler.
			// The poster uses the same authenticated hc as the bot subsystem.
			botPoster := bot.NewIssueResponseClient(hc)

			botDone, err := startBot(ctx, cmd, store, hc, tokenSource, eventRec, sysRec, r, retrySched, rec, headroomMgr)
			if err != nil {
				return err
			}

			// #99 Phase 2: expose installation token over Unix socket so
			// `symphony clone` / `symphony tree ...` can mint a fresh token
			// without the user wiring --token / SYMPHONY_GH_TOKEN by hand.
			// The server is best-effort — a failure to listen logs and
			// continues so a permissions issue on the socket dir does not
			// take down the poller.
			socketDone, err := startTokenSocket(ctx, cmd, tokenSource, stop)
			if err != nil {
				slog.WarnContext(ctx, "token socket disabled", "err", err)
			}

			// #223: Prometheus scrape endpoint hosted by the daemon
			// itself. `symphony web` runs in a different process and its
			// DefaultRegisterer is empty — the pool layer registers
			// against the daemon's in-process registry, so /metrics has
			// to be served from here. Best-effort: a bind failure logs
			// and continues so an `address already in use` does not
			// take down the poller.
			metricsDone := startMetricsListener(ctx, cmd, cfg.GetString("metrics.addr"))

			// #628: opt-in headroom context-compression proxy. headroomMgr is
			// nil when disabled (strict no-op → startHeadroom returns nil).
			// When enabled, headroomMgr was already wired into the runner/pool/
			// bot paths above; here we start its long-lived lifecycle: warm up
			// until /livez is healthy, then stop on daemon shutdown. A warm-up
			// failure logs WARN and the daemon keeps running without compression
			// — an opt-in feature must never crashloop the daemon.
			headroomDone := startHeadroom(ctx, cmd, headroomMgr)

			// #154 Layer 0: snapshot every <workspace>/<repo> every 5 min
			// to a JSONL so a future "when did this worktree go orphan?"
			// query can be answered without inotify/fanotify/auditd. The
			// goroutine is best-effort — a failure to mkdir the log dir
			// logs WARN and the daemon keeps running without snapshots.
			snapshotDone := startWorktreeSnapshotter(ctx, cmd, eventLog, cfg.ResolveWorkspaceDir(home))

			// #641: periodic worktree GC scanner. Detects worktrees whose
			// associated issue is closed (and PR merged) and removes them
			// according to worktree_gc.mode (dry_run|delete). Initial
			// default is dry_run so operators can observe candidates before
			// enabling automatic deletion. Best-effort: a disabled or
			// misconfigured GC scanner logs INFO and returns nil so the
			// daemon shutdown sequence does not block on a never-closing channel.
			gcDone := startWorktreeGC(ctx, cmd, store, cfg, ghclient.New(rec), sysRec, cfg.ResolveWorkspaceDir(home))

			// #651: periodic shared-main updater. Walks workspaceDir for
			// <repo>/main directories and runs `git fetch + reset --hard
			// origin/<base>` every minute so Claude always sees recent code.
			// Best-effort: fetch/reset errors emit WARN and the loop
			// continues — the daemon must not crashloop on a flaky network.
			mainUpdaterDone := startMainWorktreeUpdater(ctx, cmd, tokenSource, cfg.ResolveWorkspaceDir(home))

			// #382: housekeeping goroutine sweeps the eventlog tree —
			// gzip files older than `eventlogGzipAfterDays`, delete files
			// older than `eventlogRetentionDays`. Best-effort: a config
			// validation failure logs WARN and the daemon keeps booting
			// without rolling; the jsonl writers still date-roll on their
			// own, so failure only means "old days don't shrink".
			housekeeperDone := startEventlogHousekeeper(ctx, cmd, logsRoot)

			// Mark boot as stable 30 seconds after the main polling loop starts.
			time.AfterFunc(config.BootSuccessDelay, config.MarkBootSuccess)

			// #620: multi-project mode — when projects[] is configured, start
			// one ProjectRuntime goroutine per project. Legacy single-project
			// config falls back to the original single-poller path.
			var runErr error
			if projectCfgs := cfg.Projects(); len(projectCfgs) > 0 {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony daemon started in multi-project mode (projects=%d, interval=%s)\n", len(projectCfgs), cfg.GetDuration("poller.interval"))
				for _, p := range projectCfgs {
					slog.InfoContext(ctx, "daemon: multiplexing project",
						"project_url", p.ProjectURL,
						"board_issue_url", p.BoardIssueURL,
					)
					// #663: per-project startup reaper — reap stale "In progress"
					// items before the polling loop begins.
					projectID := p.ProjectID
					if projectID == "" {
						projectID = cfg.GetString("project_id")
					}
					statusFieldID := p.StatusFieldID
					if statusFieldID == "" {
						statusFieldID = cfg.GetString("status_field_id")
					}
					bot.NewStartupReaper(
						client, client,
						bot.NewClassicTokenClient(cfg.GetString("gh_classic_token")),
						botPoster,
						projectID,
						statusFieldID,
						cfg.GetStringSlice("bot.allowed_authors"),
					).Run(ctx)
				}
				// Build the failed-reset handler once; it is shared across all
				// project runtimes because the config keys it uses (gh_classic_token,
				// bot.allowed_authors) are global, not per-project.
				multiResetHandler := bot.NewFailedResetRunner(cfg, botPoster, eventRec)
				runErr = runProjectRuntimes(ctx, projectCfgs, cfg, client, r, eventRec, rlState, sysRec, retrySched, multiResetHandler)
			} else {
				poller := buildPollerForDaemon(ctx, store, cfg, client, r, state, eventRec, rlState, sysRec, retrySched)
				poller = poller.WithFailedResetHandler(bot.NewFailedResetRunner(cfg, botPoster, eventRec))
				// #663: startup reaper — transition any stale "In progress" issues
				// to Failed before the polling loop begins. Best-effort: errors are
				// logged and the daemon continues regardless.
				bot.NewStartupReaper(
					client, client,
					bot.NewClassicTokenClient(cfg.GetString("gh_classic_token")),
					botPoster,
					cfg.GetString("project_id"),
					cfg.GetString("status_field_id"),
					cfg.GetStringSlice("bot.allowed_authors"),
				).Run(ctx)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony daemon started (project=%s, interval=%s)\n", cfg.GetString("project_id"), cfg.GetDuration("poller.interval"))
				runErr = poller.Run(ctx)
			}
			if botDone != nil {
				<-botDone
			}
			if socketDone != nil {
				<-socketDone
			}
			if snapshotDone != nil {
				<-snapshotDone
			}
			if gcDone != nil {
				<-gcDone
			}
			if mainUpdaterDone != nil {
				<-mainUpdaterDone
			}
			if housekeeperDone != nil {
				<-housekeeperDone
			}
			if metricsDone != nil {
				<-metricsDone
			}
			if headroomDone != nil {
				<-headroomDone
			}
			return runErr
		},
	}
}

// startWorktreeSnapshotter spins up the periodic snapshotter (#154 Layer
// 0). It runs even when the bot is disabled because the flow runner
// creates and mutates worktrees too, so the resulting JSONL must record
// state regardless of which subsystem drives it. Returns a channel that
// closes once the goroutine exits (ctx cancellation triggers shutdown).
// On configuration failure (zero interval is not possible here, but
// future overrides could break) the helper returns nil so daemon
// shutdown does not block on a channel that never closes.
//
// #382: the snapshotter no longer owns its own log file; it writes
// through the daemon-shared *eventlog.Log so files roll daily and the
// housekeeper gzip/prunes old days alongside sys-events and bot-events.
func startWorktreeSnapshotter(ctx context.Context, cmd *cobra.Command, logger *eventlog.Log, workspaceDir string) <-chan struct{} {
	snap := bot.NewWorktreeSnapshotter(workspaceDir, logger, worktreeSnapshotInterval)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := snap.Run(ctx); err != nil {
			slog.WarnContext(ctx, "worktree snapshotter ended with error", "err", err)
		}
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony worktree snapshotter started (interval=%s, root=%s)\n", worktreeSnapshotInterval, logger.Root())
	return done
}

// backfillThreadLastEventAt scans the jsonl event log once at daemon
// startup and seeds bot_threads.last_event_at for rows that still carry
// the default empty string. Steady-state writes go through
// EventRecorder.Record so this only fires on the first boot after the
// #382 upgrade. A row with no jsonl history is left empty — the queries
// then fall through to t.updated_at via the COALESCE.
func backfillThreadLastEventAt(ctx context.Context, store *metrics.Store, log *eventlog.Log) (int, error) {
	if store == nil || log == nil {
		return 0, nil
	}
	keys, err := store.ListThreadKeysForBackfill(ctx)
	if err != nil {
		return 0, err
	}
	var n int
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		at, err := log.LastBotEventAt(ctx, k)
		if err != nil {
			slog.WarnContext(ctx, "last_event_at scan failed for thread", "thread", k, "err", err)
			continue
		}
		if at == "" {
			continue
		}
		if err := store.UpdateThreadLastEventAt(ctx, k, at); err != nil {
			slog.WarnContext(ctx, "last_event_at update failed", "thread", k, "err", err)
			continue
		}
		n++
	}
	return n, nil
}

// startEventlogHousekeeper spins up the jsonl housekeeping goroutine.
// Returns nil when the housekeeper cannot be configured so the daemon's
// shutdown sequence does not block on a never-closing channel.
func startEventlogHousekeeper(ctx context.Context, cmd *cobra.Command, root string) <-chan struct{} {
	hk, err := persistlog.NewHousekeeper(persistlog.HousekeeperConfig{
		RootDir:       root,
		GzipAfterDays: eventlogGzipAfterDays,
		RetentionDays: eventlogRetentionDays,
	})
	if err != nil {
		slog.WarnContext(ctx, "eventlog housekeeper disabled", "err", err)
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := hk.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.WarnContext(ctx, "eventlog housekeeper ended with error", "err", err)
		}
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony eventlog housekeeper started (gzip_after=%dd, retention=%dd, root=%s)\n",
		eventlogGzipAfterDays, eventlogRetentionDays, root)
	return done
}

// startTokenSocket spins up the daemon-side Unix socket server that hands
// fresh installation tokens to local CLI callers (#99). Returns a channel
// that closes once the server goroutine exits (ctx cancellation triggers
// a graceful shutdown). When the socket cannot be created (path errors,
// already in use) we return an error so the caller logs once and the
// daemon keeps running without the convenience surface.
func startTokenSocket(ctx context.Context, cmd *cobra.Command, src bot.InstallationTokenSource, cancelDaemon func()) (<-chan struct{}, error) {
	sockPath, err := daemonsock.DefaultSocketPath()
	if err != nil {
		return nil, fmt.Errorf("resolve socket path: %w", err)
	}
	srv, err := daemonsock.NewServer(sockPath, src)
	if err != nil {
		return nil, err
	}
	srv.WithShutdownCancel(cancelDaemon)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ctx); err != nil {
			slog.WarnContext(ctx, "token socket serve ended with error", "err", err)
		}
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony token socket listening at %s\n", sockPath)
	return done, nil
}

// startMetricsListener stands up the daemon-local Prometheus scrape
// endpoint on addr. The listener is in-process with the pool's
// PrometheusRecorder so a scrape returns the live counters; mounting
// /metrics on `symphony web` (a separate process) would expose an empty
// DefaultRegisterer. Bind addr is restricted to loopback to mirror #6's
// localhost-only posture for the web UI.
//
// Returns a channel that closes once the goroutine exits (ctx
// cancellation triggers graceful shutdown). On configuration error
// (invalid / non-loopback addr) the helper logs WARN and returns nil so
// the daemon's shutdown sequence does not block on a never-closing
// channel — the recorder still ticks counters in memory; only the
// scrape surface is missing.
//
// Empty addr disables the listener entirely; this is the explicit
// opt-out for deployments that scrape via a sidecar or do not want the
// extra listening socket.
func startMetricsListener(ctx context.Context, cmd *cobra.Command, addr string) <-chan struct{} {
	if strings.TrimSpace(addr) == "" {
		slog.InfoContext(ctx, "metrics listener disabled (SYMPHONY_METRICS_ADDR is empty)")
		return nil
	}
	if err := validateLoopbackAddr(addr); err != nil {
		slog.WarnContext(ctx, "metrics listener disabled", "addr", addr, "err", err)
		return nil
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", observability.MetricsHandler())
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		slog.WarnContext(ctx, "metrics listener bind failed", "addr", addr, "err", err)
		return nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		serveErr := srv.Serve(ln)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.WarnContext(ctx, "metrics listener ended with error", "err", serveErr)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony metrics listening at http://%s/metrics\n", addr)
	return done
}

// buildHeadroomManager constructs the opt-in headroom Manager (#628/#629) when
// headroom is enabled and validly configured, otherwise returns a nil
// *headroom.Manager. Returning the concrete typed nil (never an interface) is
// deliberate: callers wire it into the runner/pool/bot paths only after a
// `!= nil` check, so a disabled headroom never reaches HeadroomBaseURL as a
// typed-nil interface (which would panic) and never injects ANTHROPIC_BASE_URL.
//
//   - headroom.enabled=false → strict no-op (Debug log only, no startup noise).
//   - config invalid (bad mode / empty bin / bad port) → WARN, stay off.
//   - construction error → WARN, stay off.
func buildHeadroomManager(ctx context.Context, hr config.HeadroomConfig) *headroom.Manager {
	if !hr.Enabled {
		// Debug, not Info: enabled=false is the default and must read as a
		// build without headroom — no startup-log noise for operators who
		// never opted in.
		slog.DebugContext(ctx, "headroom disabled (headroom.enabled=false)")
		return nil
	}
	if err := config.ValidateHeadroom(hr); err != nil {
		slog.WarnContext(ctx, "headroom disabled", "err", err)
		return nil
	}
	mgr, err := headroom.New(headroom.Options{Bin: hr.Bin, Port: hr.Port, Mode: hr.Mode})
	if err != nil {
		slog.WarnContext(ctx, "headroom disabled", "err", err)
		return nil
	}
	return mgr
}

// startHeadroom drives the lifecycle of an already-constructed headroom Manager
// (#628) as a long-lived shared service. headroom warms up for ~20s on first
// load, so — unlike the per-run tinyproxy (internal/proxy) — it is started once
// and shared across all runs; this helper models the same long-lived goroutine
// + done-channel shape as startMetricsListener / startTokenSocket.
//
// mgr is nil whenever headroom is disabled/misconfigured (see
// buildHeadroomManager); startHeadroom then returns nil so the daemon's
// shutdown sequence does not block on a never-closing channel. When mgr is
// non-nil a goroutine starts headroom.bin and polls /livez until healthy; a
// warm-up failure logs WARN and the goroutine exits (the daemon keeps running
// without compression — gating then leaves every run on the direct path). On
// success it parks until ctx is cancelled, then stops the process so daemon
// shutdown reaps it cleanly.
func startHeadroom(ctx context.Context, cmd *cobra.Command, mgr *headroom.Manager) <-chan struct{} {
	if mgr == nil {
		return nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if startErr := mgr.Start(ctx); startErr != nil {
			// ctx cancellation/deadline during warm-up is shutdown, not a
			// fault. A genuine warm-up timeout is a plain error (not
			// context.DeadlineExceeded), so it still logs WARN below.
			if !errors.Is(startErr, context.Canceled) && !errors.Is(startErr, context.DeadlineExceeded) {
				slog.WarnContext(ctx, "headroom failed to become healthy; continuing without it", "err", startErr)
			}
			mgr.Stop()
			return
		}
		slog.InfoContext(ctx, "headroom proxy healthy",
			"base_url", mgr.BaseURL(),
			"mode", mgr.Mode(),
		)
		<-ctx.Done()
		mgr.Stop()
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony headroom starting (%s, mode=%s)\n", mgr.BaseURL(), mgr.Mode())
	return done
}

// validateLoopbackAddr rejects non-loopback bind targets. Mirrors
// internal/web.validateAddr — duplicated rather than shared because the
// web package owns the web-specific error wording and importing it from
// cmd just for this helper would re-introduce the cycle pressure we
// avoided by keeping observability separate from web.
func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid addr %q: %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("addr %q binds all interfaces; bind to 127.0.0.1 or localhost", addr)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("addr host %q is not a valid IP or 'localhost'", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("addr host %q is not a loopback address", host)
	}
	return nil
}

// projectStatusFlipper adapts *projects.Client to expose status mutation
// for the bot subsystems that need it (e.g. `/retry`, BacklogRocket). It
// bakes in the project ID and status field ID so callers do not need to
// carry those constants.
type projectStatusFlipper struct {
	client    *projects.Client
	projectID string
	fieldID   string
}

func (u *projectStatusFlipper) CurrentStatus(ctx context.Context, itemID string) (string, error) {
	return u.client.FetchItemStatus(ctx, u.projectID, itemID)
}

func (u *projectStatusFlipper) FlipStatus(ctx context.Context, itemID, optionID string) error {
	return u.client.UpdateStatus(ctx, u.projectID, itemID, u.fieldID, optionID)
}

// projectAttacherImpl implements bot.ProjectAttacher. It fetches the issue's
// GraphQL global node ID via the GitHub REST API, then calls
// projects.Client.AddIssueToProject to add the issue to the Projects v2 board
// and set Status=Backlog (#429).
//
// Both the REST call (FetchIssueNodeID) and the GraphQL mutations
// (AddIssueToProject) share the Classic PAT-authenticated HTTP client and
// GraphQL client respectively — same credentials as the existing StatusFlipper,
// consistent with the comment in startBotIfEnabled about why Classic PAT is
// used for Projects v2 instead of the App installation token.
type projectAttacherImpl struct {
	client    *projects.Client
	hc        *http.Client
	projectID string
	fieldID   string
}

func (a *projectAttacherImpl) AttachIssueToProject(ctx context.Context, owner, repo string, issueNumber int) error {
	nodeID, err := bot.FetchIssueNodeID(ctx, a.hc, owner, repo, issueNumber)
	if err != nil {
		return fmt.Errorf("fetch issue node ID for %s/%s#%d: %w", owner, repo, issueNumber, err)
	}
	return a.client.AddIssueToProject(ctx, a.projectID, nodeID, a.fieldID, config.StatusBacklog)
}

// flowSessionLookup adapts *bot.ThreadStore onto runner.SessionLookup so
// the flow runner can resume a Claude session that a bot mention may have
// already opened against the same worktree (#89). Keeping the adapter in
// cmd/daemon — outside both packages — avoids creating a runner → bot
// import (bot already imports runner; the reverse would cycle).
type flowSessionLookup struct {
	store *bot.ThreadStore
}

func newFlowSessionLookup(store *bot.ThreadStore) *flowSessionLookup {
	return &flowSessionLookup{store: store}
}

func (f *flowSessionLookup) LookupSession(ctx context.Context, nameWithOwner string, issueNumber int) (string, error) {
	st, _, err := f.store.Get(ctx, bot.ThreadKey{NameWithOwner: nameWithOwner, Number: issueNumber})
	if err != nil {
		return "", err
	}
	return st.SessionID, nil
}

// flowImplSessionStore adapts *bot.ThreadStore onto runner.ImplSessionStore
// so the impl runner can persist the newly issued session UUID to
// bot_threads.impl_session_id (#175). Kept in cmd/daemon to avoid the
// runner → bot import cycle.
type flowImplSessionStore struct {
	store *bot.ThreadStore
}

func newFlowImplSessionStore(store *bot.ThreadStore) *flowImplSessionStore {
	return &flowImplSessionStore{store: store}
}

func (f *flowImplSessionStore) UpsertImplSession(ctx context.Context, nameWithOwner string, issueNumber int, implSessionID string) error {
	return f.store.UpsertImplSession(ctx, nameWithOwner, issueNumber, implSessionID)
}

// poolWorktreeAdapter bridges pool.WorktreeResolver onto bot.WorktreeManager.
// It mints a fresh installation token immediately before each Resolve so the
// underlying `git clone` / `git fetch` runs with a credential that satisfies
// the same ≥10m TTL invariant the bot dispatcher already enforces. The pool
// status hint is derived from Phase: PhaseReview → StatusInReview (so the
// resolver picks the In-review worktree branch), everything else → empty
// (treated as Backlog / Discussion by the resolver).
type poolWorktreeAdapter struct {
	mgr    *bot.WorktreeManager
	mint   bot.InstallationTokenSource
	minTTL time.Duration
}

func (a *poolWorktreeAdapter) Resolve(ctx context.Context, key pool.Key) (string, error) {
	var token string
	if a.mint != nil {
		tok, err := a.mint.InstallationTokenWithMinTTL(ctx, a.minTTL)
		if err != nil {
			return "", fmt.Errorf("pool worktree adapter: mint token: %w", err)
		}
		token = tok
	}
	threadKey := bot.ThreadKey{
		NameWithOwner: key.Owner + "/" + key.Repo,
		Number:        key.IssueNumber,
	}
	status := ""
	if key.Phase == pool.PhaseReview {
		status = config.StatusInReview
	}
	return a.mgr.GetOrCreate(ctx, threadKey, status, 0, token)
}

// poolTokenAdapter wraps bot.InstallationTokenSource so the pool spawner can
// mint a sandbox GH_TOKEN with the same ≥10m TTL floor the bot path uses.
type poolTokenAdapter struct {
	source bot.InstallationTokenSource
	minTTL time.Duration
}

func (a *poolTokenAdapter) Token(ctx context.Context) (string, error) {
	return a.source.InstallationTokenWithMinTTL(ctx, a.minTTL)
}

// issuePRListerAdapter adapts *metrics.Store onto bot.IssuePRLister (#311).
// ListIssuePRsByThread returns only the PR numbers so the bot package does
// not need to import metrics directly.
type issuePRListerAdapter struct{ store *metrics.Store }

func (a *issuePRListerAdapter) ListIssuePRsByThread(ctx context.Context, threadKey string) ([]int, error) {
	rows, err := a.store.ListIssuePRs(ctx, threadKey)
	if err != nil {
		return nil, err
	}
	nums := make([]int, len(rows))
	for i, r := range rows {
		nums[i] = r.PRNumber
	}
	return nums, nil
}

// runnerPoolDestroyer adapts *pool.Manager onto runner.PoolDestroyer for
// the #232 Discussion→Ready hook. The qa pool is the only one we destroy
// at this phase boundary (review pool lives on until issue close).
type runnerPoolDestroyer struct {
	mgr *pool.Manager
}

func (a *runnerPoolDestroyer) DestroyQAPool(ctx context.Context, owner, repo string, issueNumber int, reason string) error {
	a.mgr.Destroy(ctx, pool.Key{
		Owner:       owner,
		Repo:        repo,
		IssueNumber: issueNumber,
		Phase:       pool.PhaseQA,
	}, reason)
	return nil
}

// issueWorktreeSoftDeleter enumerates and soft-deletes bot_issue_worktrees
// rows for a given thread. Satisfied by *metrics.Store.
type issueWorktreeSoftDeleter interface {
	ListIssueWorktrees(ctx context.Context, threadKey string, activeOnly bool) ([]metrics.IssueWorktreeRow, error)
	MarkIssueWorktreeRemoved(ctx context.Context, threadKey, path string) error
}

// botIssueCloseHandler adapts *pool.Manager + workspace dir onto
// bot.IssueCloseHandler. On issue close: (1) tear down both qa and review
// pools for the issue, (2) archive any review worktree on disk, (3) soft-delete
// the bot_issue_worktrees DB rows so the UI reflects the change immediately
// (without waiting for the next orphan-detection sweep), (4) best-effort context
// doc update via claude --resume or static fallback. All ops are idempotent so
// an out-of-order retry from the poller cannot harm clean state.
type botIssueCloseHandler struct {
	mgr          *pool.Manager
	workspaceDir string
	home         string
	hc           contextdoc.HTTPDoer
	poster       *bot.IssueResponseClient
	issueLinks   issueWorktreeSoftDeleter
}

func (h *botIssueCloseHandler) HandleIssueClose(ctx context.Context, owner, repo string, issueNumber int) {
	thread := fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber)
	slog.InfoContext(ctx, "issue close: destroying pools + archiving worktrees",
		"event", "daemon.issue_close.start",
		"thread", thread,
	)

	// Capture QA session ID and worktree path BEFORE destroying pools so the
	// goroutine can resume the session and set cmd.Dir correctly.
	sessionID, worktreePath := h.mgr.QAInfoForIssue(owner, repo, issueNumber)

	reports := h.mgr.DestroyAllForIssue(ctx, owner, repo, issueNumber, "issue-close")
	slog.InfoContext(ctx, "issue close: pools destroyed",
		"event", "daemon.issue_close.pools_destroyed",
		"thread", thread,
		"count", len(reports),
	)
	if err := worktree.ArchiveReviewWorktrees(ctx, h.workspaceDir, repo, issueNumber); err != nil {
		slog.WarnContext(ctx, "issue close: archive review worktrees failed",
			"event", "daemon.issue_close.archive_failed",
			"thread", thread,
			"error", err,
		)
	}

	// Immediately soft-delete the bot_issue_worktrees rows so the UI reflects
	// the close without waiting for the next orphan-detection sweep (#499).
	// MarkIssueWorktreeRemoved is idempotent: rows already removed are silently
	// skipped, so a double-fire from the orphan detector causes no harm.
	if h.issueLinks != nil {
		rows, listErr := h.issueLinks.ListIssueWorktrees(ctx, thread, true)
		if listErr != nil {
			slog.WarnContext(ctx, "issue close: list worktrees failed",
				"event", "daemon.issue_close.list_worktrees_failed",
				"thread", thread,
				"error", listErr,
			)
		} else {
			for _, row := range rows {
				if markErr := h.issueLinks.MarkIssueWorktreeRemoved(ctx, thread, row.Path); markErr != nil {
					slog.WarnContext(ctx, "issue close: mark worktree removed failed",
						"event", "daemon.issue_close.mark_worktree_removed_failed",
						"thread", thread,
						"path", row.Path,
						"error", markErr,
					)
				}
			}
			slog.InfoContext(ctx, "issue close: worktrees soft-deleted",
				"event", "daemon.issue_close.worktrees_soft_deleted",
				"thread", thread,
				"count", len(rows),
			)
		}
	}

	if h.home != "" && h.hc != nil && h.poster != nil {
		go h.updateContextDoc(owner, repo, issueNumber, sessionID, worktreePath)
	}
}

// updateContextDoc is run in a goroutine after issue close. It summarizes
// the closed sub-issue using the QA session (if available) or falls back to
// a static GitHub-API-driven re-generation. The result is posted as a comment
// on the closed sub-issue (best-effort; errors are logged only).
func (h *botIssueCloseHandler) updateContextDoc(owner, repo string, issueNumber int, sessionID, worktreePath string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	thread := bot.ThreadKey{
		NameWithOwner: owner + "/" + repo,
		Number:        issueNumber,
	}

	postComment := func(body string) {
		if err := h.poster.Post(ctx, thread, body); err != nil {
			slog.Warn("issue close: post context doc comment failed",
				"event", "daemon.issue_close.comment_failed",
				"thread", fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber),
				"err", err,
			)
		}
	}

	// Fetch the issue tree to resolve the top-level parent (owner of _index.md).
	tree, err := contextdoc.FetchTree(ctx, h.hc, owner, repo, issueNumber)
	if err != nil {
		slog.Warn("issue close: fetch tree failed",
			"event", "daemon.issue_close.fetch_tree_failed",
			"thread", fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber),
			"err", err,
		)
		postComment(fmt.Sprintf("⚠️ Context Doc の自動更新に失敗しました。（理由: %v）", err))
		return
	}
	top := tree.TopLevel

	// Incremental state update: always update _state: header and Sub-issues table
	// regardless of Claude session availability. Best-effort — errors are logged only.
	if top.Number != issueNumber {
		if err := contextdoc.MarkSubIssueClosed(h.home, top.Owner, top.Repo, top.Number, issueNumber); err != nil {
			slog.Warn("issue close: mark sub-issue closed in context docs failed",
				"event", "daemon.issue_close.mark_sub_closed_failed",
				"thread", fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber),
				"err", err,
			)
		}
	} else {
		if err := contextdoc.MarkTopLevelClosed(h.home, top.Owner, top.Repo, top.Number); err != nil {
			slog.Warn("issue close: mark top-level closed in context docs failed",
				"event", "daemon.issue_close.mark_top_closed_failed",
				"thread", fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber),
				"err", err,
			)
		}
	}

	// Case C: top-level issue closed — skip SyncFromGitHub and completion comment.
	// Context Doc sync is only meaningful when a sub-issue closes and its parent
	// _index.md must be updated. When the top-level itself closes, MarkTopLevelClosed
	// above has already applied the incremental state change; no full re-generation
	// is required and no completion comment should be posted.
	if top.Number == issueNumber {
		slog.InfoContext(ctx, "issue close: top-level closed, skipping context doc sync",
			"event", "daemon.issue_close.top_level_skip",
			"thread", fmt.Sprintf("%s/%s#%d", owner, repo, issueNumber),
		)
		return
	}

	if sessionID != "" {
		summary, serr := contextdoc.SummarizeWithClaude(ctx, sessionID, worktreePath)
		if serr != nil {
			slog.Warn("issue close: claude summarize failed, falling back to static sync",
				"event", "daemon.issue_close.summarize_failed",
				"session", sessionID,
				"err", serr,
			)
			if _, ferr := contextdoc.SyncFromGitHub(ctx, h.hc, h.home, owner, repo, issueNumber, true); ferr != nil {
				slog.Warn("issue close: fallback static sync failed",
					"event", "daemon.issue_close.static_sync_failed",
					"err", ferr,
				)
				postComment(fmt.Sprintf("⚠️ Context Doc の自動更新に失敗しました。（Claude 要約: %v）", serr))
				return
			}
			postComment(fmt.Sprintf("⚠️ Claude 要約に失敗したため静的再生成で Context Doc を更新しました。（理由: %v）", serr))
			return
		}

		sections := map[string]string{
			"Status":         summary.Status,
			"Goal":           summary.Goal,
			"Adopted Design": summary.AdoptedDesign,
		}
		if uerr := contextdoc.UpdateIndexSections(h.home, top.Owner, top.Repo, top.Number, sections); uerr != nil {
			slog.Warn("issue close: update index sections failed",
				"event", "daemon.issue_close.update_sections_failed",
				"err", uerr,
			)
			postComment(fmt.Sprintf("⚠️ Context Doc の自動更新に失敗しました。（理由: %v）", uerr))
			return
		}
		postComment(fmt.Sprintf("✅ 親 issue #%d の Context Doc を更新しました（Status / Goal / Adopted Design）", top.Number))
		return
	}

	// No QA session available: fall back to static re-generation.
	if _, ferr := contextdoc.SyncFromGitHub(ctx, h.hc, h.home, owner, repo, issueNumber, true); ferr != nil {
		slog.Warn("issue close: static sync failed",
			"event", "daemon.issue_close.static_sync_failed",
			"err", ferr,
		)
		postComment(fmt.Sprintf("⚠️ Context Doc の自動更新に失敗しました。（理由: %v）", ferr))
		return
	}
	postComment(fmt.Sprintf("✅ 親 issue #%d の Context Doc を静的再生成しました（Claude セッションなし）", top.Number))
}

// startPoolManagerIfEnabled constructs the pool.Manager + Breaker pair when
// SYMPHONY_POOL_ENABLED is true. Returns (nil, nil, nil, nil) when disabled
// so the dispatcher stays on the legacy on-demand RunBot flow. The returned
// shutdown closure must be called before the daemon exits — it drains the
// manager (bounded by DrainTimeout + ShutdownGrace) so in-flight turns
// finish cleanly.
func startPoolManagerIfEnabled(
	ctx context.Context,
	daemonCfg *config.Config,
	home string,
	hc *http.Client,
	worktreeMgr *bot.WorktreeManager,
	tokenSource bot.InstallationTokenSource,
	metricsRecorder pool.MetricsRecorder,
	sysRec *sysevent.Recorder,
	headroomMgr *headroom.Manager,
) (*pool.Manager, *pool.Breaker, func(), error) {
	if !daemonCfg.Runner().PoolEnabled {
		return nil, nil, func() {}, nil
	}

	// The 10m TTL floor mirrors botInstallTokenMinTTL (#73): a pool process
	// MUST survive past the bot run's worst-case completion budget, which
	// the bot path already bounds at 10m.
	const poolTokenMinTTL = 10 * time.Minute

	maxProcessAge := time.Duration(daemonCfg.Runner().PoolMaxProcessAgeMin) * time.Minute
	// #629: assign the headroom provider as an interface only when the Manager
	// is real; a typed-nil *headroom.Manager in the interface field would panic
	// in HeadroomBaseURL. nil interface → pool spawns stay on the direct path.
	var headroomProvider runner.HeadroomProvider
	if headroomMgr != nil {
		headroomProvider = headroomMgr
	}
	spawner, err := pool.NewBwrapSpawner(pool.BwrapSpawnerConfig{
		Cfg:  daemonCfg,
		Home: home,
		Worktrees: &poolWorktreeAdapter{
			mgr:    worktreeMgr,
			mint:   tokenSource,
			minTTL: poolTokenMinTTL,
		},
		TokenSource: &poolTokenAdapter{
			source: tokenSource,
			minTTL: poolTokenMinTTL,
		},
		// botGitIdentity is bot-package internal; the adapter relies on
		// the BotName-driven identity flow already set up by newBotRunner,
		// so leaving these empty falls back to the worktree's inherited
		// git config. PR-B2 ships without the per-pool author override —
		// the long-running claude doesn't push commits on the QA phase,
		// and PR review commits keep the same author config from the
		// worktree clone.
		GitAuthorName:  "",
		GitAuthorEmail: "",
		// #280: OAuth refresh guards. MaxProcessAge drives the spawn-time
		// refresh margin (token outlives the pool). OAuthRefreshInterval
		// keeps host credentials fresh between pool rotations so the next
		// spawn always finds a valid token (20 min ≈ 3× / MaxProcessAge).
		MaxProcessAge:        maxProcessAge,
		OAuthRefreshInterval: 20 * time.Minute,
		// #420: surface bwrap stderr in System Log when a pool process
		// dies within 1s of spawn (e.g. missing sandbox bind path).
		SysEvents: sysRec,
		// #629: gate ANTHROPIC_BASE_URL injection for pool processes.
		Headroom: headroomProvider,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build pool bwrap spawner: %w", err)
	}

	mgrCfg := pool.ManagerConfig{
		IdleTimeout:       time.Duration(daemonCfg.Runner().PoolIdleTimeoutMin) * time.Minute,
		MaxSize:           daemonCfg.Runner().PoolMaxSize,
		DrainTimeout:      time.Duration(daemonCfg.Runner().PoolDrainTimeoutSec) * time.Second,
		ShutdownGrace:     time.Duration(daemonCfg.Runner().PoolShutdownGraceSec) * time.Second,
		MaxProcessAge:     time.Duration(daemonCfg.Runner().PoolMaxProcessAgeMin) * time.Minute,
		IdleSweepInterval: 30 * time.Second,
		Metrics:           metricsRecorder,
		// #646: thread-context priming. Snapshots issue body + latest N
		// comments at every Spawn and bakes them into --append-system-prompt
		// so the long-running process survives boundary crossings
		// (max-process-age rotation, mode-switch restart, idle eviction,
		// crash respawn) with prior thread context intact.
		Priming: bot.NewIssuePrimingProvider(hc, 0, 0, 0),
	}
	mgr := pool.NewManager(mgrCfg, spawner)
	breaker := pool.NewBreaker(pool.BreakerConfig{
		FailureThreshold: daemonCfg.Runner().PoolCircuitBreakerThreshold,
		RecoveryTimeout:  time.Duration(daemonCfg.Runner().PoolCircuitBreakerRecoverySec) * time.Second,
	})

	slog.InfoContext(ctx, "pool manager enabled",
		"idle_timeout", mgrCfg.IdleTimeout,
		"max_size", mgrCfg.MaxSize,
		"drain_timeout", mgrCfg.DrainTimeout,
		"shutdown_grace", mgrCfg.ShutdownGrace,
		"max_process_age", mgrCfg.MaxProcessAge,
		"breaker_threshold", daemonCfg.Runner().PoolCircuitBreakerThreshold,
		"breaker_recovery", time.Duration(daemonCfg.Runner().PoolCircuitBreakerRecoverySec)*time.Second,
	)

	shutdown := func() {
		ctx, cancel := context.WithTimeout(context.Background(), mgrCfg.DrainTimeout+mgrCfg.ShutdownGrace)
		defer cancel()
		reports := mgr.Close(ctx)
		for _, r := range reports {
			if r.ForcedKill {
				slog.Warn("pool manager shutdown: pool SIGKILL'd", "exit_code", r.ExitCode)
			}
		}
	}
	return mgr, breaker, shutdown, nil
}

// startBot spins up the bot poller in parallel with the main poller.
// Returns the goroutine's completion channel so the daemon can wait for it
// during shutdown.
//
// hc and tokenSource are built once at the daemon level (#76: the same
// installation token now powers the coding sandbox too) and threaded in
// here so the bot does not re-mint a parallel transport.
func startBot(ctx context.Context, cmd *cobra.Command, store *metrics.Store, hc *http.Client, tokenSource bot.InstallationTokenSource, eventRec *bot.EventRecorder, sysRec *sysevent.Recorder, codingRunner *runner.Runner, retrySched *retry.Scheduler, rec *metrics.Recorder, headroomMgr *headroom.Manager) (<-chan struct{}, error) {
	// #629: when headroom is enabled+constructed, every legacy RunBot turn gets
	// ANTHROPIC_BASE_URL stamped (gated on Manager.Healthy()) via this wrapped
	// RunFunc. nil headroomMgr → headroomRunFn is plain runner.RunBot, so the
	// disabled path uses the identical default and bot dispatchers are not
	// touched below. headroomMgr is passed as the interface only when non-nil to
	// avoid a typed-nil HeadroomProvider.
	headroomRunFn := runner.RunFunc(runner.RunBot)
	if headroomMgr != nil {
		headroomRunFn = runner.WithHeadroomRunFunc(headroomMgr, runner.RunBot)
	}
	// Projects v2 GraphQL is not exposed to GitHub Apps with the granular
	// permissions we need; even with Organization Projects=Read the API
	// returns "Resource not accessible by integration" for user-owned
	// projects. Fall back to the existing Classic PAT (GH_CLASSIC_TOKEN,
	// which already drives the symphony coding poller and has the right
	// `read:project` scope). The App credential still drives comments/
	// issues so replies are attributed to the bot identity.
	botProjects := projects.NewClient(cfg.GetString("gh_classic_token"))
	threads := bot.NewThreadStore(store.StateDB())
	repoCursors := bot.NewRepoStore(store.StateDB())
	projectItems := bot.NewProjectItemStore(store.StateDB())
	comments := bot.NewCommentClient(hc)

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("get home dir for bot: %w", err)
	}

	// Materialize the host's ~/.claude/skills/ allowlist into the sandbox cache
	// so bot runs see the same skill set as the human operator. Sync prunes
	// stale entries and surfaces missing/unknown skills via the returned
	// Report. A missing allowlist file is fatal — running the bot without an
	// explicit skill manifest would silently bind nothing.
	sandboxBaseDir := filepath.Join(home, ".config", "symphony", "sandbox")
	skillCacheDir := filepath.Join(home, ".config", "symphony", "sandbox-cache", "skills")
	hostSkillsDir := filepath.Join(home, ".claude", "skills")
	skillReport, err := skillcache.Sync(sandboxBaseDir, hostSkillsDir, skillCacheDir)
	if err != nil {
		return nil, fmt.Errorf("sync sandbox skill cache: %w", err)
	}
	slog.InfoContext(ctx, "bot sandbox skill cache synced",
		"allowed", len(skillReport.Allowed),
		"copied", len(skillReport.Copied),
		"missing", skillReport.Missing,
		"pruned", skillReport.Pruned,
	)

	// #419: materialize the embedded gh PATH shim under
	// <sandboxBaseDir>/bin/gh so the bwrap config in BuildWorkSandboxConfig
	// can ro-bind it unconditionally. The shim is the sole capture point for
	// github_api_calls accounting (#416); treating its absence as recoverable
	// would silently break metrics, and bwrap itself aborts every spawn when
	// the bind source is missing. Fail-fast so the operator sees the problem
	// at startup rather than via cascading pool deaths in System Log.
	sandboxBinDir := filepath.Join(sandboxBaseDir, "bin")
	if err := sandbox.InstallGhShim(sandboxBinDir); err != nil {
		return nil, fmt.Errorf("install gh PATH shim: %w", err)
	}
	slog.InfoContext(ctx, "sandbox gh PATH shim installed", "path", filepath.Join(sandboxBinDir, sandbox.GhShimName))

	poster := bot.NewIssueResponseClient(hc)
	// #102: WorktreeManager owns the in-process worktree lifecycle. The
	// installation token is minted by the dispatcher just before
	// Resolve() so it has at least 10 minutes of remaining TTL when the
	// resolver runs `git clone` / `git fetch` with extraHeader injection.
	// SYMPHONY_WORKSPACE_DIR / [workspace] dir flows through cfg here so
	// non-default workspace roots are honored everywhere.
	// The same WorktreeManager is shared between the mention dispatcher and
	// the clarify runner so both paths resolve to the same on-disk
	// worktree and Claude session (#136, #410).
	workspaceDir := cfg.ResolveWorkspaceDir(home)
	worktreeMgr := bot.NewWorktreeManager(threads, workspaceDir).
		WithOrphanCommentPoster(poster).
		WithEventRecorder(eventRec).
		WithSysEventRecorder(sysRec).
		WithIssueLinkRecorder(store)
	worktreeResolver := bot.NewWorktreeResolver(worktreeMgr)

	// #274 D / #563: backfill runner. Seeds bot_issue_worktrees from the
	// current `git worktree list` of every cloned repo so worktrees that
	// pre-date the schema show up on the Issues detail page without waiting
	// for a recreate/invalidate event. Unlike the original one-shot guard,
	// the backfiller is idempotent (INSERT OR IGNORE) and is also called
	// after each PhaseImpl runner.Run completion and on an hourly sweep so
	// transient misses are recovered quickly without daemon restart.
	backfillRec := observability.NewBackfillRecorder()
	backfiller := bot.NewIssueLinksBackfiller(store, workspaceDir, daemonRepoOwnerLookup(ctx, store)).
		WithObserver(backfillRec)
	backfiller.Run(ctx, bot.TriggerStartup)
	// Wire the runner hook so every PhaseImpl completion triggers an async sweep.
	codingRunner.WithBackfillHook(func(hookCtx context.Context) {
		backfiller.Run(hookCtx, bot.TriggerRunner)
	})
	// #223: Prometheus recorder shared between the pool layer (warm /
	// destroy / restart / hit / miss / breaker events) and the
	// dispatcher (mention latency / turn duration / token usage). The
	// /metrics scrape endpoint mounted on the existing Gin server
	// surfaces all series. Registered against the default registry so
	// the web server's promhttp.Handler() picks them up without further
	// wiring.
	poolMetrics := observability.NewPrometheusRecorder()

	// #231: pool.Manager DI. Returns nil when SYMPHONY_POOL_ENABLED=false;
	// the dispatcher then keeps every mention on the legacy on-demand
	// RunBot flow. The shutdown closure is invoked after the poller
	// returns so in-flight turns can drain.
	poolMgr, poolBreaker, poolShutdown, err := startPoolManagerIfEnabled(ctx, cfg, home, hc, worktreeMgr, tokenSource, poolMetrics, sysRec, headroomMgr)
	if err != nil {
		return nil, err
	}

	// #410: Clarify runner is constructed before the dispatcher deps so
	// `/clarify` mentions can be routed to it. Uses the classic token for
	// GitHub REST reads (parent/sibling fetch) and the App installation
	// token for the Claude sandbox. The shared worktreeResolver ensures
	// clarify and subsequent @-mention Q&A use the same worktree. Unlike
	// the previous Status-triggered flow, no project status updater is
	// wired — `/clarify` never flips status.
	clarifyRunner := bot.NewClarifyRunner(cfg, home, store, poster, tokenSource, worktreeResolver).
		WithEventRecorder(eventRec)
	// #629: route /clarify model calls through headroom when enabled+healthy.
	if headroomMgr != nil {
		clarifyRunner = clarifyRunner.WithRunFn(headroomRunFn)
	}

	// #361/#517: detection_events recorder. Records comment/reaction detection
	// lag for the /detection-log UI. Shared across all components that observe
	// GitHub events (Poller, BacklogRocketRunner, ReadyRocketRunner, Dispatcher).
	detectionRec := detectionevent.NewRecorder(store)

	sessionMgr := bot.NewSessionManager(threads)
	// #629: the main mention runner routes model calls through headroom when
	// enabled+healthy via the wrapped RunFunc. nil headroomMgr leaves it on the
	// default RunBot path (legacy behavior).
	botRunner := newBotRunner(cfg, home, tokenSource, rec)
	if headroomMgr != nil {
		botRunner = botRunner.WithRunFn(headroomRunFn)
	}
	// sharedDeps holds all project-agnostic dispatcher dependencies. The
	// per-project fields (CommandBoardIssueNumbers, StatusFlipper,
	// ProjectAttacher) are set per-project in the loop below (#622).
	sharedDeps := bot.DispatcherDeps{
		Sessions:          bot.NewSessionResolver(sessionMgr, threads),
		SessionClearer:    sessionMgr,
		Worktrees:         worktreeResolver,
		Runner:            botRunner,
		Poster:            poster,
		Reactor:           poster,
		Guard:             threads,
		TokenSource:       tokenSource,
		Throttle:          bot.ThrottleFromConfig(cfg),
		CostCap:           bot.CostCapFromConfig(cfg),
		Throttles:         bot.ThrottlesByMode(cfg),
		CostCaps:          bot.CostCapsByMode(cfg),
		BotName:           cfg.GetString("bot.bot_name"),
		Events:            eventRec,
		ClarifyDispatcher: clarifyRunner,
		SysEventRecorder:  sysRec,
		// #236: per-mention dedup state shared with #221's on-demand
		// fallback. The same *sql.DB underlies bot_threads / bot_quota /
		// bot_mentions so all three live inside one process.
		MentionStore: bot.NewMentionStore(store.StateDB()),
		// #222: opt-in pool restart on sub-mode switch. The dispatcher
		// reads this flag once at construction; production wires it
		// from SYMPHONY_POOL_RESTART_ON_MODE_SWITCH / config.toml.
		PoolRestartOnModeSwitch: cfg.Runner().PoolRestartOnModeSwitch,
		// #223: same recorder threaded into pool.ManagerConfig.Metrics
		// so the dispatcher and the pool emit into one registry.
		PoolMetrics: poolMetrics,
		// #252: workspace root used by the `/retry force` recovery path
		// to glob and rename the per-issue worktrees. Shares the same
		// resolution as the WorktreeManager above so the dispatcher and
		// the runner agree on where impl worktrees live.
		WorkspaceDir: workspaceDir,
		// #346: label-based command-board detection. Picks up issues
		// labelled SYMPHONY_BOT_COMMAND_BOARD_LABEL (default
		// "claude-command-board") at dispatch time so newly created
		// command-board issues are honoured without an env update.
		// Returns nil when the label is empty so the dispatcher's
		// nil-check disables label detection cleanly.
		CommandBoardChecker: bot.NewCommandBoardLabelChecker(cfg.Runner().BotCommandBoardLabel, hc),
		// #271: `/retry` slash command dependencies. The same scheduler
		// instance the poller uses for auto-retry; the metrics store for
		// last-run lookup; the projects updater for the Failed → Ready
		// status flip. All three must be non-nil for the handler to
		// accept retry mentions.
		RetryStore:     store,
		RetryScheduler: retrySched,
		// #517: wire detection recorder so the dispatcher records skip_reason
		// for throttle-skipped and session-limit turns in the Detection Log.
		Detection: detectionRec,
	}
	slog.InfoContext(ctx, "bot retry path enabled",
		"event", "bot.retry.wired",
		"retry_store", "metrics.Store",
		"retry_scheduler", "retry.Scheduler",
		"status_flipper", "projects.Client",
	)
	if poolMgr != nil {
		sharedDeps.Pool = poolMgr
		sharedDeps.Breaker = poolBreaker
		// #232 hook 1: wire the runner-side destroyer so the impl phase
		// drops the qa pool before archiving the qa worktree (#220 order:
		// destroy first so claude releases file handles before rename).
		codingRunner.WithPoolDestroyer(&runnerPoolDestroyer{mgr: poolMgr})
	}

	// #37: enable PR-direct mentions. The same projects.Client that drives
	// FetchItems also resolves a PR's parent Issue via raw GraphQL; the
	// CommentClient gains a parallel /pulls/comments stream. Both paths are
	// opt-in via WithPRDirectMentions so legacy tests stay on the #31 path.
	prResolver := bot.NewPRParentResolver(botProjects)

	// #159: Ready flip daemon runner. Dispatched when an item enters Ready status.
	// Defers to symphony poller when 🚀 reaction is present; posts a guide comment otherwise.
	readyFlipRunner := bot.NewReadyFlipRunner(cfg, threads, poster).
		WithEventRecorder(eventRec)

	// #255: Ready 🚀 guide-comment runner. When an allowed user reacts with 🚀
	// on a Ready issue, posts a one-time comment guiding them to move back to
	// Backlog first (idempotent via RocketReadyWarnedMarker).
	readyRocketRunner := bot.NewReadyRocketRunner(cfg, poster).
		WithDetectionRecorder(detectionRec)

	// #232 hook 2: when the pool is enabled, wire the close handler so a
	// CLOSED-state Issue tears down both phase pools and archives review
	// worktrees. nil when pool is disabled — poller still filters closed
	// items from its emit stream, just no destroy fires.
	var closeHandler bot.IssueCloseHandler
	if poolMgr != nil {
		closeHandler = &botIssueCloseHandler{
			mgr:          poolMgr,
			workspaceDir: workspaceDir,
			home:         home,
			hc:           hc,
			poster:       poster,
			issueLinks:   store,
		}
	}

	classicHC := bot.NewClassicTokenClient(cfg.GetString("gh_classic_token"))

	// #622: resolve per-project configs. When projectCfgs is non-empty (multi-project
	// mode) one bot poller is started per project, each with its own board issue
	// number scope and per-project status flipper / attacher. Legacy single-project
	// mode uses the global cfg as before.
	projectCfgs := cfg.Projects()
	var botPollerDones []<-chan struct{}

	startPerProjectBot := func(perProjectCfg *config.Config, boardIssueURL, projectID, statusFieldID string, piStore bot.ProjectItemRepository) {
		// Per-project status flipper for the `/retry` slash command.
		perFlipper := &projectStatusFlipper{
			client:    botProjects,
			projectID: projectID,
			fieldID:   statusFieldID,
		}
		// Per-project attacher for command-board–created issues.
		perAttacher := &projectAttacherImpl{
			client:    botProjects,
			hc:        classicHC,
			projectID: projectID,
			fieldID:   statusFieldID,
		}
		// Derive command-board issue numbers from board_issue_url (#622).
		// Fall back to the global env list so existing single-project
		// operators keep working without config changes.
		cmdBoardNums := cfg.Runner().BotCommandBoardIssueNumbers
		if n, ok := bot.ParseBoardIssueNumber(boardIssueURL); ok {
			cmdBoardNums = []int{n}
		}

		perDeps := sharedDeps
		perDeps.CommandBoardIssueNumbers = cmdBoardNums
		perDeps.StatusFlipper = perFlipper
		perDeps.ProjectAttacher = perAttacher

		perSink := bot.NewDispatcher(perDeps)

		// #350: In Review CI dispatcher scoped to this project's sink.
		perInReviewCIRunner := bot.NewInReviewCIRunner(perProjectCfg, perSink, &issuePRListerAdapter{store}).
			WithQuotaReader(threads)

		// #328: context doc sweeper scoped to this project.
		perContextDocSweeper := bot.NewContextDocSweeper(perProjectCfg, home)

		// #520: PR body checker scoped to this project.
		perPRBodyChecker := bot.NewPRBodyChecker(perProjectCfg, &issuePRListerAdapter{store}, store, workspaceDir)

		started, doneCh := bot.StartWithProjectItems(ctx, botProjects, perProjectCfg,
			repoCursors, comments, perSink, prResolver, comments, comments,
			readyFlipRunner, readyRocketRunner, sysRec, closeHandler,
			&issuePRListerAdapter{store}, piStore,
			perContextDocSweeper, detectionRec, perInReviewCIRunner,
			threads, poster, poster, perPRBodyChecker)
		if !started {
			return
		}
		slog.InfoContext(ctx, "bot poller starting in parallel",
			"project", projectID,
			"board_issue_url", boardIssueURL,
			"interval", cfg.GetDuration("bot.interval"),
		)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony bot poller started (project=%s, interval=%s)\n",
			projectID, cfg.GetDuration("bot.interval"))
		botPollerDones = append(botPollerDones, doneCh)
	}

	if len(projectCfgs) > 0 {
		// Multi-project mode: start one bot poller per project (#622).
		// Pass nil for the projectItems store so the shared bot_project_items
		// table is not co-mingled across projects (each project's scope is
		// already isolated via FetchItems(projectID)).
		for _, p := range projectCfgs {
			projectID := p.ProjectID
			if projectID == "" {
				projectID = cfg.GetString("project_id")
			}
			statusFieldID := p.StatusFieldID
			if statusFieldID == "" {
				statusFieldID = cfg.GetString("status_field_id")
			}
			perProjectCfg := cfg.CloneForProject(projectID, statusFieldID)
			startPerProjectBot(perProjectCfg, p.BoardIssueURL, projectID, statusFieldID, nil)
		}
	} else {
		// Single-project (legacy) mode: start one bot poller with global cfg.
		// Pass projectItems so the DB-backed store is used as before (#622 back-compat).
		startPerProjectBot(cfg, "", cfg.GetString("project_id"), cfg.GetString("status_field_id"), projectItems)
	}

	if len(botPollerDones) == 0 {
		// No poller started (disabled or all refused to start).
		if poolShutdown != nil {
			poolShutdown()
		}
		return nil, nil
	}

	// #563: start the hourly backfill sweep now that at least one bot poller
	// is confirmed running. The goroutine stops when ctx is cancelled so the
	// daemon does not exit before an in-progress sweep completes.
	sweeperDone := make(chan struct{})
	go func() {
		defer close(sweeperDone)
		backfiller.RunSweeper(ctx, backfillSweepInterval)
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony backfill sweeper started (interval=%s)\n", backfillSweepInterval)

	// Chain all poller done channels + pool shutdown + sweeper into one signal
	// so the daemon's shutdown sequence waits for all background work to finish.
	wrapped := make(chan struct{})
	go func() {
		for _, ch := range botPollerDones {
			<-ch
		}
		if poolShutdown != nil {
			poolShutdown()
		}
		<-sweeperDone
		close(wrapped)
	}()
	return wrapped, nil
}

// newBotRunner constructs a BotRunner wired with the given token source.
// When cfg.GetDuration("bot.timeout") is positive it overrides the built-in DefaultBotTimeout,
// letting operators tune the per-turn Q&A wall-clock cap via config.toml or
// SYMPHONY_BOT_TIMEOUT without touching source code.
//
// rec is the daemon's shared *metrics.Recorder. It satisfies
// ghtailer.Recorder so each gh invocation captured by the sandbox PATH
// shim (#416) lands in github_api_calls alongside the host-helper rows
// already wired via ghclient.New(rec) at the coding-runner level. A nil
// rec disables ingestion; the post-run tail then no-ops.
func newBotRunner(cfg *config.Config, home string, ts bot.InstallationTokenSource, rec *metrics.Recorder) *bot.BotRunner {
	r := bot.NewBotRunner(cfg, home).WithTokenSource(ts).WithGhCallSink(rec)
	if cfg.GetDuration("bot.timeout") > 0 {
		r = r.WithTimeout(cfg.GetDuration("bot.timeout"))
	}
	return r
}

// validateGitHubAppConfig builds the shared *http.Client and
// InstallationTokenSource from the GitHub App config. Returns an error
// (possibly wrapping bot.ErrIncomplete) when the config is invalid so the
// daemon can exit BEFORE calling RecordStartup(), preventing System Log
// flooding during crashloops (#525).
//
// On success, hc is the tokened client ready for all GitHub API calls and
// tokenSource is the raw source for paths that need to mint sandbox tokens.
func validateGitHubAppConfig(app config.GithubAppConfig) (*http.Client, bot.InstallationTokenSource, error) {
	hcForTokenSource, err := bot.NewClient(app)
	if err != nil {
		if errors.Is(err, bot.ErrIncomplete) {
			return nil, nil, fmt.Errorf("GitHub App config is incomplete (#76 made it mandatory for the coding sandbox GH_TOKEN): %w", err)
		}
		return nil, nil, fmt.Errorf("build github app client: %w", err)
	}
	tokenSource, err := bot.NewInstallationTokenSource(hcForTokenSource, app)
	if err != nil {
		return nil, nil, fmt.Errorf("build installation token source: %w", err)
	}
	return bot.NewTokenedClient(tokenSource), tokenSource, nil
}

// daemonRepoOwnerLookup snapshots bot_threads at startup into a
// `repo → owner` map so the issue-worktree backfill (#274 D) can build a
// canonical ThreadKey without making a GitHub API call. When two threads
// disagree on the owner for the same `repo`, the latest-seen wins (this
// should not happen in practice — symphony's workspace layout is keyed
// by bare repo name — but the resolution stays deterministic).
//
// Returns nil-safe lookup that always answers `ok=false` when the store
// is nil or empty; the backfill then skips repos it cannot resolve.
func daemonRepoOwnerLookup(ctx context.Context, store *metrics.Store) bot.RepoOwnerLookup {
	owners := map[string]string{}
	if store != nil {
		summaries, err := store.ListThreadSummaries(ctx, 0, 0)
		if err != nil {
			slog.WarnContext(ctx, "daemon: thread summary read failed; backfill will skip ambiguous repos",
				"err", err,
			)
		}
		for i := range summaries {
			o, r, ok := bot.RepoOwnerFromThreadKey(summaries[i].ThreadKey)
			if !ok {
				continue
			}
			owners[r] = o
		}
	}
	return func(_ context.Context, repo string) (string, bool) {
		o, ok := owners[repo]
		return o, ok && o != ""
	}
}

// startMainWorktreeUpdater spins up the periodic shared-main updater (#651).
// It ticks every minute, walks workspaceDir for <repo>/main directories, and
// runs UpdateMain on each one so Claude always sees recent code when entering a
// sandbox. Best-effort: errors are warn-logged and the ticker continues — the
// daemon must not crashloop on a flaky network or a missing token.
//
// Returns nil when tokenSource is nil (safety valve) so the daemon shutdown
// sequence does not block on a channel that never closes.
func startMainWorktreeUpdater(
	ctx context.Context,
	cmd *cobra.Command,
	tokenSource bot.InstallationTokenSource,
	workspaceDir string,
) <-chan struct{} {
	if tokenSource == nil {
		slog.WarnContext(ctx, "worktree: startMainWorktreeUpdater: no token source, skipping",
			"event", "worktree.main_updater_skipped")
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		const interval = time.Minute
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				entries, err := os.ReadDir(workspaceDir)
				if err != nil {
					slog.WarnContext(ctx, "worktree: startMainWorktreeUpdater: readdir failed",
						"event", "worktree.main_updater_warn",
						"dir", workspaceDir, "error", err)
					continue
				}
				token, tokErr := tokenSource.InstallationToken(ctx)
				if tokErr != nil {
					slog.WarnContext(ctx, "worktree: startMainWorktreeUpdater: mint token failed",
						"event", "worktree.main_updater_warn",
						"error", tokErr)
					continue
				}
				for _, entry := range entries {
					if !entry.IsDir() {
						continue
					}
					repo := entry.Name()
					mainDir := filepath.Join(workspaceDir, repo, "main")
					owner, ownerErr := worktree.RemoteOwner(ctx, mainDir)
					if ownerErr != nil {
						// Not a git dir or no remote — skip silently.
						continue
					}
					_ = worktree.UpdateMain(ctx, owner, repo, workspaceDir, token)
				}
			}
		}
	}()
	_ = cmd // reserved for future cobra-based flag lookups (mirrors peer funcs)
	return done
}

// startWorktreeGC spins up the periodic worktree GC scanner (#641).
// It runs every worktree_gc.interval (default 6h) and removes worktrees
// whose associated issue is closed (and PR merged, when one exists).
//
// The initial default mode is dry_run: candidates are logged and recorded
// as worktree.gc_skipped events without touching the filesystem. Operators
// switch to mode=delete via config to enable actual removal.
//
// Returns nil (no-op) when worktree_gc.enabled is false so the daemon
// startup sequence and shutdown sequence are unaffected.
func startWorktreeGC(
	ctx context.Context,
	cmd *cobra.Command,
	store *metrics.Store,
	cfg *config.Config,
	gh *ghclient.Client,
	sysRec *sysevent.Recorder,
	workspaceDir string,
) <-chan struct{} {
	gcCfg := cfg.WorktreeGC()
	if !gcCfg.Enabled {
		slog.InfoContext(ctx, "worktree gc disabled (worktree_gc.enabled=false)")
		return nil
	}

	issueClient := githubapi.NewGHIssueStateClient(gh)
	prClient := githubapi.NewGHPRStateClient(gh)
	scanner := worktree.NewGCScanner(store, issueClient, prClient, sysRec, workspaceDir)

	dryRun := gcCfg.Mode != "delete"

	done := make(chan struct{})
	go func() {
		defer close(done)

		ticker := time.NewTicker(gcCfg.Interval)
		defer ticker.Stop()

		// Run once immediately on startup so the first cycle doesn't wait 6h.
		slog.InfoContext(ctx, "worktree gc initial scan", "mode", gcCfg.Mode)
		if err := worktree.RunWorktreeGCOnce(ctx, scanner, dryRun); err != nil && !errors.Is(err, context.Canceled) {
			slog.WarnContext(ctx, "worktree gc scan failed", "err", err)
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				slog.InfoContext(ctx, "worktree gc periodic scan", "mode", gcCfg.Mode)
				if err := worktree.RunWorktreeGCOnce(ctx, scanner, dryRun); err != nil && !errors.Is(err, context.Canceled) {
					slog.WarnContext(ctx, "worktree gc scan failed", "err", err)
				}
			}
		}
	}()
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony worktree gc started (mode=%s, interval=%s)\n", gcCfg.Mode, gcCfg.Interval)
	return done
}

// buildPollerForDaemon wires a Poller around the provided collaborators.
// The retry.Scheduler is shared with the bot dispatcher (#271) so the
// auto-retry path and the `/retry` slash command enforce the same per-item
// quota; the daemon constructs it once and passes the same instance to
// both subsystems. A nil scheduler is rejected upstream — the test
// guarantees this function always sees a non-nil one (#192).
func buildPollerForDaemon(
	_ context.Context,
	_ *metrics.Store,
	daemonCfg *config.Config,
	client symphony.ProjectClient,
	r symphony.Runner,
	state *symphony.State,
	eventRec symphony.EventLogger,
	rlState *ratelimit.State,
	sysRec *sysevent.Recorder,
	sched *retry.Scheduler,
) *symphony.Poller {
	return symphony.NewPoller(client, r, state, daemonCfg).
		WithScheduler(sched).
		WithEventLogger(eventRec).
		WithRateLimitState(rlState).
		WithSysEventRecorder(sysRec)
}

// runProjectRuntimes starts one per-project Poller goroutine for each entry in
// projects. Each project receives its own *symphony.State for per-project item
// dedup, while a shared ConcurrencyTracker enforces the global max_concurrent_runs
// limit across all projects. A fatal error in one project's runtime is logged and
// that goroutine exits; other runtimes continue running (the shared ctx is not
// cancelled). Returns nil once all runtimes have stopped.
//
// failedResetHandler is called when a polled item transitions to Failed status.
// Pass nil to disable the reset behaviour (e.g. when the bot is not started).
func runProjectRuntimes(
	ctx context.Context,
	projectCfgs []config.ProjectConfig,
	globalCfg *config.Config,
	client symphony.ProjectClient,
	r symphony.Runner,
	eventRec symphony.EventLogger,
	rlState *ratelimit.State,
	sysRec *sysevent.Recorder,
	sched *retry.Scheduler,
	failedResetHandler symphony.FailedResetHandler,
) error {
	// Shared global concurrency gate — all per-project pollers count against the
	// same max_concurrent_runs limit so no single project starves the others.
	tracker := symphony.NewConcurrencyTracker()

	var wg sync.WaitGroup
	for _, p := range projectCfgs {
		p := p

		// Resolve per-project IDs, falling back to global config when not set.
		projectID := p.ProjectID
		if projectID == "" {
			projectID = globalCfg.GetString("project_id")
		}
		statusFieldID := p.StatusFieldID
		if statusFieldID == "" {
			statusFieldID = globalCfg.GetString("status_field_id")
		}

		// Per-project State ensures item-ID dedup is scoped to each project's
		// own in-progress set; global concurrency is enforced via the tracker.
		perProjState := symphony.NewState()
		perProjCfg := globalCfg.CloneForProject(projectID, statusFieldID)
		poller := buildPollerForDaemon(ctx, nil, perProjCfg, client, r, perProjState, eventRec, rlState, sysRec, sched).
			WithProjectLabel(p.ProjectURL).
			WithConcurrencyTracker(tracker)
		if failedResetHandler != nil {
			poller = poller.WithFailedResetHandler(failedResetHandler)
		}
		rt := symphony.NewProjectRuntime(p.ProjectURL, p.BoardIssueURL, poller)

		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := rt.Run(ctx); err != nil {
				slog.ErrorContext(ctx, "project runtime exited with error",
					"event", "daemon.project_runtime.fatal",
					"project_url", rt.ProjectURL(),
					"err", err,
				)
			}
		}()
	}

	wg.Wait()
	return nil
}
