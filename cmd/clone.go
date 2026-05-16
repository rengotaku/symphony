package cmd

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/worktree"
)

// cloneCmd backs `symphony clone <owner/repo>` and is the first user-
// facing entry point for the symphony worktree subsystem on a fresh host
// (#99 Phase 2). It is a thin wrapper around worktree.EnsureMain — the
// CLI's job is parsing the user input, resolving the token, and
// translating worktree errors into a one-line message.
//
// Argument shapes accepted:
//
//	symphony clone owner/repo
//	symphony clone https://github.com/owner/repo
//	symphony clone https://github.com/owner/repo.git
//
// The on-disk target is `<workspace.dir>/<repo>/main`, matching the
// layout the bot/runner already use so a follow-up `symphony tree add`
// drops sibling worktrees alongside it.
func cloneCmd() *cobra.Command {
	var flagToken string
	c := &cobra.Command{
		Use:   "clone <owner/repo>",
		Short: "Clone <repo> into the symphony workspace",
		Long: "Clone <owner>/<repo> into <workspace.dir>/<repo>/main, the canonical " +
			"main worktree the symphony bot and runner share. Token resolution: " +
			"--token > SYMPHONY_GH_TOKEN env > daemon socket. Falls back to ambient " +
			"git credentials when no token is available.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			owner, repo, err := parseRepoArg(args[0])
			if err != nil {
				return err
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}
			workspaceDir := config.LoadWorkspaceDir(home)

			token, err := resolveCLIToken(cmd.Context(), flagToken)
			if err != nil {
				return err
			}

			if err := worktree.EnsureMain(cmd.Context(), owner, repo, worktree.AddOptions{
				WorkspaceDir: workspaceDir,
				Token:        token,
			}); err != nil {
				return err
			}

			mainDir := filepath.Join(workspaceDir, repo, "main")
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "cloned %s/%s into %s\n", owner, repo, mainDir)
			return nil
		},
	}
	c.Flags().StringVar(&flagToken, "token", "", "GitHub installation token (else SYMPHONY_GH_TOKEN env, else daemon socket)")
	return c
}

// parseRepoArg accepts either `owner/repo` shorthand or a full GitHub
// URL (`https://github.com/owner/repo[.git]`) and returns the owner/repo
// pair. SSH URLs (`git@github.com:owner/repo`) are intentionally not
// supported — the worktree subsystem only knows how to inject extraHeader
// over HTTPS origins, so accepting ssh would create a silent
// degrades-to-ambient case the user did not opt into.
func parseRepoArg(raw string) (owner, repo string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("clone: argument required")
	}
	// Reject ssh-style remotes (`git@github.com:owner/repo.git`,
	// `ssh://...`). The worktree subsystem only knows how to inject
	// extraHeader over HTTPS, so accepting ssh would silently degrade
	// the token path to ambient auth the user did not opt into.
	if strings.HasPrefix(raw, "ssh://") || strings.HasPrefix(raw, "git://") || strings.Contains(raw, "@") {
		return "", "", fmt.Errorf("clone: only owner/repo or https://github.com/<owner>/<repo> are supported, got %s", raw)
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, perr := url.Parse(raw)
		if perr != nil {
			return "", "", fmt.Errorf("clone: parse url: %w", perr)
		}
		if u.Host != "github.com" {
			return "", "", fmt.Errorf("clone: only github.com URLs are supported, got %s", u.Host)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return "", "", fmt.Errorf("clone: expected /<owner>/<repo>, got %s", u.Path)
		}
		owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	} else {
		parts := strings.Split(raw, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("clone: expected owner/repo, got %s", raw)
		}
		owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	}
	return owner, repo, nil
}
