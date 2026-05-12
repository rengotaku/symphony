package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"symphony/internal/config"
	"symphony/internal/static"
)

// Run starts the web server with graceful shutdown driven by ctx
// cancellation. Blocks until the server exits.
//
// Returns the first error from ListenAndServe / Shutdown, or nil on a clean
// shutdown.
func Run(ctx context.Context, cfg *config.WebConfig) error {
	if err := validateAddr(cfg.Addr); err != nil {
		return err
	}

	srv := &http.Server{
		Addr:         cfg.Addr,
		Handler:      Routes(static.Handler()),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
		IdleTimeout:  cfg.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "symphony web listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// validateAddr rejects non-loopback bind addresses. Issue #6 "やってはいけ
// ないこと" #1 forbids 0.0.0.0 / external IPs; this check enforces the rule
// at the entry point so an operator typo cannot accidentally expose the UI.
// Empty host (e.g. ":7117") is also rejected — it binds all interfaces and
// is equivalent to 0.0.0.0.
func validateAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --addr %q: %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("--addr %q binds all interfaces; bind to 127.0.0.1 or localhost (#6 localhost-only)", addr)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("--addr host %q is not a valid IP or 'localhost'", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("--addr host %q is not a loopback address (#6 localhost-only; 0.0.0.0 and external IPs are forbidden)", strings.TrimSpace(host))
	}
	return nil
}
