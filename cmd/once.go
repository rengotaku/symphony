package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"symphony/internal/bot"
	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/runner"
	"symphony/internal/symphony"
)

func onceCmd() *cobra.Command {
	var dryRun bool

	c := &cobra.Command{
		Use:   "once",
		Short: "Process a single Ready item (or list with --dry-run)",
		Long:  "Fetch Ready items and process the first one. Use --dry-run to list without updating status.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// #554: fail-fast on misconfigured bot model aliases before any work.
			if err := config.ValidateBotModelAliases(cfg); err != nil {
				return err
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
			rec := metrics.NewRecorder(metricsDir, store)

			// #76: build the GitHub App installation token source so the
			// sandbox GH_TOKEN comes from the App, same as the daemon path.
			hc, err := bot.NewClient(cfg.GitHubApp())
			if err != nil {
				if errors.Is(err, bot.ErrIncomplete) {
					return fmt.Errorf("GitHub App config is incomplete (#76 made it mandatory for the coding sandbox GH_TOKEN): %w", err)
				}
				return fmt.Errorf("build github app client: %w", err)
			}
			tokenSource, err := bot.NewInstallationTokenSource(hc, cfg.GitHubApp())
			if err != nil {
				return fmt.Errorf("build installation token source: %w", err)
			}

			client := projects.NewClient(cfg.GetString("gh_classic_token"))
			r, err := runner.NewRunner(cfg, rec, tokenSource)
			if err != nil {
				return fmt.Errorf("create runner: %w", err)
			}
			// #531: record runner-created worktrees to bot_issue_worktrees so
			// the Issues detail page lists them without waiting for the backfill.
			r = r.WithIssueLinkRecorder(store)

			items, err := symphony.Once(cmd.Context(), client, cfg, r, dryRun)
			if err != nil {
				return err
			}

			w := cmd.OutOrStdout()
			if len(items) == 0 {
				_, _ = fmt.Fprintln(w, "no Ready items found")
				return nil
			}

			_, _ = fmt.Fprintf(w, "Ready items (%d):\n", len(items))
			for i, item := range items {
				_, _ = fmt.Fprintf(w, "  %d. [%s] %s\n     %s\n", i+1, item.ID, item.Title, item.URL)
			}

			if dryRun {
				_, _ = fmt.Fprintln(w, "\n[dry-run] no status updates performed")
			}
			return nil
		},
	}

	c.Flags().BoolVar(&dryRun, "dry-run", false, "list Ready items without updating status")
	return c
}
