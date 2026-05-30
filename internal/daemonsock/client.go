package daemonsock

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// RequestShutdown sends POST /shutdown to the daemon socket at sockPath,
// instructing the daemon to begin a graceful shutdown. The daemon responds
// with 202 Accepted immediately; actual shutdown happens asynchronously so
// the socket may close before the caller processes the response.
//
// Returns os.ErrNotExist (wrapped) when no socket file exists, mirroring
// FetchToken's contract so callers can handle "daemon not running" uniformly.
func RequestShutdown(ctx context.Context, sockPath string) error {
	if _, err := os.Stat(sockPath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("daemonsock: socket %s not found (daemon not running?): %w", sockPath, os.ErrNotExist)
		}
		return fmt.Errorf("daemonsock: stat %s: %w", sockPath, err)
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	httpc := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/shutdown", http.NoBody)
	if err != nil {
		return err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("daemonsock: POST /shutdown: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("daemonsock: POST /shutdown: unexpected status %d", resp.StatusCode)
	}
	return nil
}
