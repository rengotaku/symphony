package cmd

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/web"
)

func webCmd() *cobra.Command {
	var (
		addr            string
		shutdownTimeout time.Duration
	)

	cmd := &cobra.Command{
		Use:   "web",
		Short: "Start the local web UI server",
		Long: `Start the local web UI HTTP server.

The server binds to 127.0.0.1 only (localhost-only by design — exposing
the UI to non-loopback addresses is rejected at startup). Frontend assets
are served from the embedded ` + "`internal/static`" + ` filesystem, with SPA
history routing fallback to index.html.

Configuration precedence: --addr / --shutdown-timeout flags > SYMPHONY_WEB_*
env vars > [web] section of ~/.config/symphony/config.toml > built-in defaults.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			webCfg, err := config.LoadWeb(cmd.Context())
			if err != nil {
				return fmt.Errorf("load web config: %w", err)
			}

			if cmd.Flags().Changed("addr") {
				webCfg.Addr = addr
			}
			if cmd.Flags().Changed("shutdown-timeout") {
				webCfg.ShutdownTimeout = shutdownTimeout
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return web.Run(ctx, webCfg)
		},
	}

	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:7117", "bind address (host:port); must be a loopback address")
	cmd.Flags().DurationVar(&shutdownTimeout, "shutdown-timeout", 10*time.Second, "graceful shutdown timeout")

	return cmd
}
