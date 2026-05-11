package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"symphony/internal/static"
)

const defaultAddr = "127.0.0.1:7117"

func webCmd() *cobra.Command {
	var addr string

	cmd := &cobra.Command{
		Use:   "web",
		Short: "Start the web UI server",
		Long: `Start a local HTTP server that serves the Symphony web UI.

The server binds to localhost only (127.0.0.1) by default.
Use --addr to override the bind address.

Default address: ` + defaultAddr,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			srv := &http.Server{
				Addr:    addr,
				Handler: newWebMux(),
			}

			errCh := make(chan error, 1)
			go func() {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "symphony web listening on http://%s\n", addr)
				if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
					errCh <- err
				}
				close(errCh)
			}()

			select {
			case <-ctx.Done():
				return srv.Shutdown(context.Background())
			case err := <-errCh:
				return err
			}
		},
	}

	cmd.Flags().StringVar(&addr, "addr", defaultAddr, "bind address (host:port), default: 127.0.0.1:7117")

	return cmd
}

func newWebMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "ok")
	})
	mux.Handle("/", static.Handler())
	return mux
}
