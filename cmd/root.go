// Package cmd wires Cobra commands to internal services.
package cmd

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/logger"
)

// Version is set at build time.
var Version = "dev"

var (
	cfg        *config.Config
	logOut     io.Writer = os.Stderr
	rootDocsFS fs.FS
)

var rootCmd = &cobra.Command{
	Use:   "symphony",
	Short: "GitHub Projects v2 daemon for automated Claude agent dispatch",
	PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
		// version does not need config; logs reads its own state; web runs
		// without GitHub credentials and loads its own [web] config inside
		// the subcommand (see internal/config.LoadWeb).
		// clone/tree subcommands (#99) only need the workspace dir and
		// resolve their token via socket/flag/env — forcing GH_CLASSIC_TOKEN
		// on first-time users who just want to clone would be a papercut.
		switch cmd.Name() {
		case "version", "logs", "web", "proxy-stats", "clone", "add", "list", "rm", "tree":
			return nil
		}
		c, err := config.Load(cmd.Context())
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		cfg = c
		slog.SetDefault(logger.New(logOut, logger.Options{
			AppEnv:   c.GetString("app_env"),
			LogLevel: c.GetString("log_level"),
		}))
		return nil
	},
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the version",
	RunE: func(cmd *cobra.Command, _ []string) error {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "symphony version %s\n", Version)
		return err
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
	rootCmd.AddCommand(daemonCmd())
	rootCmd.AddCommand(onceCmd())
	rootCmd.AddCommand(statusCmd())
	rootCmd.AddCommand(statsCmd())
	rootCmd.AddCommand(logsCmd())
	rootCmd.AddCommand(webCmd())
	rootCmd.AddCommand(proxyStatsCmd())
	rootCmd.AddCommand(cloneCmd())
	rootCmd.AddCommand(treeCmd())
}

// Execute runs the root command with a background context.
// docsFS is the fs.FS for the embedded docs/ directory; pass nil to disable the docs API.
func Execute(docsFS fs.FS) error {
	rootDocsFS = docsFS
	return rootCmd.ExecuteContext(context.Background())
}
