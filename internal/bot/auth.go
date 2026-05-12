// Package bot implements GitHub App authentication for the symphony bot
// feature: building an *http.Client whose installation token is generated from
// a JWT and auto-refreshed on expiry.
package bot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"

	"symphony/internal/config"
)

// ErrIncomplete is returned when the GitHub App config is missing required
// fields. Callers can check this with errors.Is to decide whether to disable
// the bot feature gracefully.
var ErrIncomplete = errors.New("github app config incomplete")

// NewClient builds an *http.Client that authenticates as the GitHub App
// installation described by cfg. The underlying transport (ghinstallation)
// generates a JWT from the PEM at cfg.PrivateKeyPath, exchanges it for an
// installation token, and refreshes the token automatically before its
// 1-hour TTL expires.
//
// All three cfg fields are required. Returns ErrIncomplete (wrapped) when any
// of them is missing so the caller can disable the bot feature without
// confusing low-level parse errors.
func NewClient(cfg config.GithubAppConfig) (*http.Client, error) {
	if cfg.AppID == 0 || cfg.InstallationID == 0 || cfg.PrivateKeyPath == "" {
		return nil, fmt.Errorf("%w: app_id=%d installation_id=%d private_key_path=%q",
			ErrIncomplete, cfg.AppID, cfg.InstallationID, cfg.PrivateKeyPath)
	}

	keyPath, err := expandHome(cfg.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("expand private key path: %w", err)
	}

	tr, err := ghinstallation.NewKeyFromFile(http.DefaultTransport, cfg.AppID, cfg.InstallationID, keyPath)
	if err != nil {
		return nil, fmt.Errorf("github app transport: %w", err)
	}

	return &http.Client{
		Transport: tr,
		Timeout:   30 * time.Second,
	}, nil
}

// InstallationTokenSource mints a GitHub App installation token on demand.
// The returned string is the same short-lived (~1h) token the bot's host-side
// http.Client uses; injecting it into the bot sandbox lets Issue Ops / PR Ops
// drive `gh issue edit` / `git push` / `gh pr edit` as the App's bot identity
// (#59) without keeping a long-lived write-capable PAT around.
//
// The token is minted just before each sandbox launch — there is no caching
// here. Long PR Ops runs that outlive the 1h TTL rely on the underlying
// ghinstallation transport's auto-refresh, but the in-sandbox token is the
// snapshot at launch time and will not be refreshed mid-run; the spec accepts
// this trade-off (mint-on-demand, no second long-lived PAT).
type InstallationTokenSource interface {
	InstallationToken(ctx context.Context) (string, error)
}

// installationTokenSourceFunc is the closure adapter for
// InstallationTokenSource. Callers wrap a `func(context.Context) (string,
// error)` literal so test wiring does not need a separate struct.
type installationTokenSourceFunc func(ctx context.Context) (string, error)

func (f installationTokenSourceFunc) InstallationToken(ctx context.Context) (string, error) {
	return f(ctx)
}

// NewInstallationTokenSource builds an InstallationTokenSource from the
// http.Client returned by NewClient. The Transport must be the
// ghinstallation transport (i.e. the client returned by NewClient — not a
// plain PAT-authenticated client) because only that transport exposes
// `Token(ctx)` for on-demand minting.
//
// Returns an error when the transport is not ghinstallation so misconfigured
// callers fail loudly rather than silently shipping no write credential to
// the sandbox.
func NewInstallationTokenSource(hc *http.Client) (InstallationTokenSource, error) {
	if hc == nil {
		return nil, errors.New("installation token source: http client is nil")
	}
	tr, ok := hc.Transport.(*ghinstallation.Transport)
	if !ok {
		return nil, fmt.Errorf("installation token source: transport is %T, want *ghinstallation.Transport", hc.Transport)
	}
	return installationTokenSourceFunc(func(ctx context.Context) (string, error) {
		return tr.Token(ctx)
	}), nil
}

// expandHome replaces a leading "~/" with the user's home directory so callers
// can write paths like "~/.config/symphony/github-app.pem" in env vars or toml.
func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}
