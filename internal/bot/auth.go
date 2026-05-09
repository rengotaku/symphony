// Package bot implements GitHub App authentication for the symphony bot
// feature: building an *http.Client whose installation token is generated from
// a JWT and auto-refreshed on expiry.
package bot

import (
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
