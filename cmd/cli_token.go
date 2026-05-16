package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"symphony/internal/daemonsock"
)

// resolveCLIToken implements the token resolution order shared by the
// `symphony clone` and `symphony tree add` subcommands (#99 Phase 2):
//
//  1. --token flag (CI / scripted callers that own the credential)
//  2. SYMPHONY_GH_TOKEN env (operator-level fallback)
//  3. daemon Unix socket (mint via running `symphony daemon`)
//
// An empty result is permitted: callers may proceed with ambient git
// credentials (SSH origin, ~/.netrc). The function only errors when a
// step explicitly fails — e.g. the socket file exists but the daemon
// returned an HTTP error. Missing socket is treated as "not running" and
// degrades silently to ambient auth.
func resolveCLIToken(ctx context.Context, flagToken string) (string, error) {
	if t := strings.TrimSpace(flagToken); t != "" {
		return t, nil
	}
	if t := strings.TrimSpace(os.Getenv("SYMPHONY_GH_TOKEN")); t != "" {
		return t, nil
	}
	sockPath, err := daemonsock.DefaultSocketPath()
	if err != nil {
		return "", fmt.Errorf("resolve socket path: %w", err)
	}
	tok, err := daemonsock.FetchToken(ctx, sockPath)
	if err != nil {
		// Daemon not running → degrade to ambient auth. The worktree
		// subsystem then runs git without extraHeader injection.
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return tok, nil
}
