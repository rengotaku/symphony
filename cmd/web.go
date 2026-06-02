package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/daemonsock"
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
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// Check whether a new config is on probation and roll back if it has
			// failed to start too many times. When rollback happens, the daemon is
			// notified via its Unix socket so it also restarts with the stable config.
			notifyDaemon := func(ctx context.Context) {
				sockPath, sockErr := daemonsock.DefaultSocketPath()
				if sockErr != nil {
					slog.WarnContext(ctx, "web: rollback: cannot resolve daemon socket path", "err", sockErr)
					return
				}
				if err := daemonsock.RequestShutdown(ctx, sockPath); err != nil {
					slog.WarnContext(ctx, "web: rollback: daemon shutdown notification failed (best-effort)", "err", err)
				}
			}
			if err := config.CheckPendingAndMaybeRollback(ctx, notifyDaemon); err != nil {
				slog.WarnContext(ctx, "web: rollback check failed (non-fatal)", "err", err)
			}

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

			// Mark boot as stable 30 seconds after the HTTP listener starts.
			// The AfterFunc goroutine is killed automatically if the process exits
			// before the timer fires (e.g. bind failure), so this is safe to set
			// unconditionally before web.Run.
			time.AfterFunc(config.BootSuccessDelay, config.MarkBootSuccess)

			return web.Run(ctx, webCfg, rootDocsFS)
		},
	}

	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:7117", "bind address (host:port); must be a loopback address")
	cmd.Flags().DurationVar(&shutdownTimeout, "shutdown-timeout", 10*time.Second, "graceful shutdown timeout")

	return cmd
}
