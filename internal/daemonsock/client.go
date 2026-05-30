package daemonsock

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"
)

// RequestShutdown sends POST /shutdown to the daemon socket at sockPath and
// returns once the 202 Accepted response is received. The daemon's graceful
// shutdown proceeds asynchronously — the caller does not need to wait for the
// process to exit.
//
// Returns os.ErrNotExist (wrapped) when the socket file is absent so callers
// can distinguish "daemon not running" from a network error.
func RequestShutdown(ctx context.Context, sockPath string) error {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	httpc := &http.Client{
		Timeout: 5 * time.Second,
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
