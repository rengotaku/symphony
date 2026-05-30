package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/projects"
)

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "List In Progress items",
		Long:  "Fetch and display all items currently In Progress in the GitHub Project.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client := projects.NewClient(cfg.GetString("gh_classic_token"))

			items, err := client.FetchItems(cmd.Context(), cfg.GetString("project_id"), config.StatusInProgress)
			if err != nil {
				return err
			}

			w := cmd.OutOrStdout()
			if len(items) == 0 {
				_, _ = fmt.Fprintln(w, "no In Progress items")
				return nil
			}

			_, _ = fmt.Fprintf(w, "In Progress (%d):\n", len(items))
			for i, item := range items {
				_, _ = fmt.Fprintf(w, "  %d. [%s] %s\n     %s\n", i+1, item.ID, item.Title, item.URL)
			}
			return nil
		},
	}
}
