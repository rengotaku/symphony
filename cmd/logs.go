package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"symphony/internal/logview"
)

func logsCmd() *cobra.Command {
	var follow bool
	var raw bool
	var tail int

	c := &cobra.Command{
		Use:   "logs <branch>",
		Short: "Display log entries for a branch",
		Long: `Display the most recent log entries for the given branch name.

The branch argument can be a branch name (e.g. feat/issue-99-c0946220)
or an item-id prefix (e.g. PVTI_lAHOADGA).

Use -f to stream new output as it arrives (tail -f style).
Use --raw to print raw JSONL lines instead of formatted output.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch := args[0]

			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}

			logPath, err := logview.FindLatestLog(cmd.Context(), branch, home)
			if err != nil {
				return err
			}

			w := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(w, "Branch:  %s\nLog:     %s\n\n",
				branch, filepath.Base(logPath))

			if follow {
				_, _ = fmt.Fprintln(w, "(following — press Ctrl+C to stop)")
				// Print last `tail` entries first, then follow
				if err := logview.Tail(w, logPath, tail, raw); err != nil {
					return err
				}
				return logview.Follow(cmd.Context(), w, logPath, raw)
			}

			return logview.Tail(w, logPath, tail, raw)
		},
	}

	c.Flags().BoolVarP(&follow, "follow", "f", false, "stream new log entries (tail -f style)")
	c.Flags().BoolVar(&raw, "raw", false, "print raw JSONL lines")
	c.Flags().IntVar(&tail, "tail", 10, "number of entries to show")

	return c
}
