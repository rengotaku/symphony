package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"symphony/internal/metrics"
)

func statsCmd() *cobra.Command {
	var (
		month  string
		kind   string
		repo   string
		last   int
		format string
	)

	c := &cobra.Command{
		Use:   "stats",
		Short: "Show metrics statistics",
		Long:  "Show token usage, run history, and statistics from past symphony runs.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if month != "" {
				if _, err := time.Parse("2006-01", month); err != nil {
					return fmt.Errorf("invalid --month format, expected YYYY-MM: %w", err)
				}
			}
			if last <= 0 {
				return fmt.Errorf("--last must be a positive integer")
			}

			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}
			dbPath := filepath.Join(home, ".config", "symphony", "metrics.db")

			store, err := metrics.Open(dbPath)
			if err != nil {
				return fmt.Errorf("open metrics db: %w", err)
			}
			defer func() { _ = store.Close() }()

			ctx := cmd.Context()
			f := metrics.Filter{Month: month, Kind: kind, Repo: repo}

			monthly, err := store.MonthlyStats(ctx, f)
			if err != nil {
				return fmt.Errorf("monthly stats: %w", err)
			}
			kindStats, err := store.KindStats(ctx, f)
			if err != nil {
				return fmt.Errorf("kind stats: %w", err)
			}
			repoStats, err := store.RepoStats(ctx, f)
			if err != nil {
				return fmt.Errorf("repo stats: %w", err)
			}
			recent, err := store.RecentRuns(ctx, last, f)
			if err != nil {
				return fmt.Errorf("recent runs: %w", err)
			}

			w := cmd.OutOrStdout()

			if format == "json" {
				out := map[string]any{
					"monthly": monthly,
					"kinds":   kindStats,
					"repos":   repoStats,
					"recent":  recent,
				}
				enc := json.NewEncoder(w)
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}

			// テキスト出力
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			tpln := func(a ...any) { _, _ = fmt.Fprintln(tw, a...) }
			tpf := func(format string, a ...any) { _, _ = fmt.Fprintf(tw, format, a...) }

			// セクション1: 月次合計
			tpln("=== 月次合計 ===")
			tpln("Month\tRuns\tFailures\tTotal Tokens")
			tpln("-----\t----\t--------\t------------")
			for _, s := range monthly {
				tpf("%s\t%d\t%d\t%d\n", s.Month, s.Runs, s.Failures, s.TotalTokens)
			}
			tpln()

			// セクション2: Issue種別平均
			tpln("=== Issue種別平均 ===")
			tpln("Kind\tRuns\tAvg Tokens")
			tpln("----\t----\t----------")
			for _, s := range kindStats {
				tpf("%s\t%d\t%.0f\n", s.Kind, s.Runs, s.AvgTokens)
			}
			tpln()

			// セクション3: リポジトリ別
			tpln("=== リポジトリ別 ===")
			tpln("Repo\tRuns\tFailures\tFailure Rate%\tAvg Tokens")
			tpln("----\t----\t--------\t-------------\t----------")
			for _, s := range repoStats {
				tpf("%s\t%d\t%d\t%.1f%%\t%.0f\n",
					s.Repo, s.Runs, s.Failures, s.FailureRate, s.AvgTokens)
			}
			tpln()

			// セクション4: 直近N件
			tpf("=== 直近 %d 件 ===\n", last)
			tpln("Started At\tItem ID\tRepo\tKind\tStatus\tTokens\tDuration")
			tpln("----------\t-------\t----\t----\t------\t------\t--------")
			for _, s := range recent {
				tpf("%s\t%s\t%s\t%s\t%s\t%d\t%ds\n",
					s.StartedAt, s.ItemID, s.Repo, s.Kind, s.Status, s.TotalTokens, s.DurationSec)
			}

			return tw.Flush()
		},
	}

	c.Flags().StringVar(&month, "month", "", "filter by month (YYYY-MM)")
	c.Flags().StringVar(&kind, "kind", "", "filter by issue kind (feat|fix|docs)")
	c.Flags().StringVar(&repo, "repo", "", "filter by repo (owner/name)")
	c.Flags().IntVar(&last, "last", 10, "number of recent runs to show")
	c.Flags().StringVar(&format, "format", "text", "output format (text|json)")

	return c
}
