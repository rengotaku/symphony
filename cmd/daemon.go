package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"symphony/internal/bot"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/runner"
	"symphony/internal/runner/skillcache"
	"symphony/internal/symphony"
)

func daemonCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Start the polling daemon",
		Long:  "Start the polling daemon that monitors GitHub Projects v2 for Ready items and dispatches them.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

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
			rec := metrics.NewRecorder(metricsDir, store)

			client := projects.NewClient(cfg.GHClassicToken)
			state := symphony.NewState()
			r, err := runner.NewRunner(cfg, rec)
			if err != nil {
				return fmt.Errorf("create runner: %w", err)
			}
			poller := symphony.NewPoller(client, r, state, cfg)

			botDone, err := startBotIfEnabled(ctx, cmd, store)
			if err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony daemon started (project=%s, interval=%s)\n", cfg.ProjectID, cfg.PollInterval)
			runErr := poller.Run(ctx)
			if botDone != nil {
				<-botDone
			}
			return runErr
		},
	}
}

// startBotIfEnabled spins up the bot poller in parallel with the main poller.
// Returns the goroutine's completion channel so the daemon can wait for it
// during shutdown. Returns (nil, nil) when the bot is disabled.
//
// Misconfiguration of the GitHub App credentials while BotEnabled=true is a
// hard error: silent fallback would mask a config mistake the operator
// almost certainly wants to know about.
func startBotIfEnabled(ctx context.Context, cmd *cobra.Command, store *metrics.Store) (<-chan struct{}, error) {
	if !cfg.BotEnabled {
		return nil, nil
	}

	// Defense-in-depth: bot's sandbox GH_TOKEN must be a read-only PAT,
	// distinct from the coding flow's SandboxPAT. Refuse to start the bot
	// if it is missing — silently falling back to SandboxPAT would give
	// claude push/PR rights in Q&A mode (#26 review).
	if cfg.SandboxBotPAT == "" {
		return nil, errors.New("SYMPHONY_BOT_ENABLED=true but SYMPHONY_SANDBOX_BOT_PAT is unset; mint a read-only Fine-grained PAT (Contents/Metadata/Issues/PullRequests = Read) and export it before enabling the bot")
	}

	// #29: the Processing Status option ID is required for the dispatcher's
	// exclusive lock. There is no sensible default — the option must be
	// added manually in Project v2 and its ID exported. Failing fast here
	// is required by the spec (排他制御が崩れるため早期 abort).
	if cfg.BotProjectStatusProcessing == "" {
		return nil, errors.New("SYMPHONY_BOT_ENABLED=true but SYMPHONY_BOT_PROJECT_STATUS_PROCESSING is unset; add a Processing option to the Project's Status field and export its option ID before enabling the bot")
	}

	// #29: the bot identity (GitHub App's bot login, without the `[bot]`
	// suffix) is rendered into the system prompt so claude addresses itself
	// by the right name. There is no sensible default — every deployment has
	// a different App.
	if cfg.BotName == "" {
		return nil, errors.New("SYMPHONY_BOT_ENABLED=true but SYMPHONY_BOT_NAME is unset; export the GitHub App's bot login (e.g. `symphony-bot-acme`, without the `[bot]` suffix) before enabling the bot")
	}

	hc, err := bot.NewClient(cfg.GithubApp)
	if err != nil {
		if errors.Is(err, bot.ErrIncomplete) {
			return nil, fmt.Errorf("SYMPHONY_BOT_ENABLED=true but GitHub App config is incomplete: %w", err)
		}
		return nil, fmt.Errorf("build bot github client: %w", err)
	}
	// #59: the same ghinstallation transport that drives the host-side
	// http.Client also mints the installation tokens we inject into Issue
	// Ops / PR Ops sandboxes. Building the source here ties the two
	// together so a misconfigured daemon can't reach the dispatcher
	// without a working mint hook.
	tokenSource, err := bot.NewInstallationTokenSource(hc)
	if err != nil {
		return nil, fmt.Errorf("build bot installation token source: %w", err)
	}
	// Projects v2 GraphQL is not exposed to GitHub Apps with the granular
	// permissions we need; even with Organization Projects=Read the API
	// returns "Resource not accessible by integration" for user-owned
	// projects. Fall back to the existing Classic PAT (GH_CLASSIC_TOKEN,
	// which already drives the symphony coding poller and has the right
	// `read:project` scope). The App credential still drives comments/
	// issues so replies are attributed to the bot identity.
	botProjects := projects.NewClient(cfg.GHClassicToken)
	threads := bot.NewThreadStore(store.DB())
	repoCursors := bot.NewRepoStore(store.DB())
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

	poster := bot.NewIssueResponseClient(hc)
	sink := bot.NewDispatcher(bot.DispatcherDeps{
		Sessions:                bot.NewSessionResolver(bot.NewSessionManager(threads), threads),
		Worktrees:               bot.NewWorktreeResolver(bot.NewWorktreeManager(threads, home)),
		Runner:                  bot.NewBotRunner(cfg, home).WithTokenSource(tokenSource),
		Poster:                  poster,
		Reactor:                 poster,
		Guard:                   threads,
		Throttle:                bot.ThrottleFromConfig(cfg),
		CostCap:                 bot.CostCapFromConfig(cfg),
		Throttles:               bot.ThrottlesByMode(cfg),
		CostCaps:                bot.CostCapsByMode(cfg),
		ProjectStatus:           botProjects,
		ProjectID:               cfg.ProjectID,
		StatusFieldID:           cfg.StatusFieldID,
		ProjectStatusProcessing: cfg.BotProjectStatusProcessing,
		BotName:                 cfg.BotName,
	})
	// #37: enable PR-direct mentions. The same projects.Client that drives
	// FetchItems also resolves a PR's parent Issue via raw GraphQL; the
	// CommentClient gains a parallel /pulls/comments stream. Both paths are
	// opt-in via WithPRDirectMentions so legacy tests stay on the #31 path.
	prResolver := bot.NewPRParentResolver(botProjects)
	started, done := bot.StartWithCommentsAndPR(ctx, botProjects, cfg, repoCursors, comments, sink, prResolver, comments)
	if !started {
		return nil, nil
	}
	slog.InfoContext(ctx, "bot poller starting in parallel", "interval", cfg.BotPollInterval, "project", cfg.ProjectID)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony bot poller started (interval=%s)\n", cfg.BotPollInterval)
	return done, nil
}
