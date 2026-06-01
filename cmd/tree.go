package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"symphony/internal/config"
	"symphony/internal/worktree"
)

// treeCmd groups the per-issue worktree CLI surface added in #99 Phase 2.
// All three subcommands (`add`, `list`, `rm`) are thin wrappers around
// internal/worktree's public API — the symphony native stdout format is
// described in docs/cli.md (#99 decision: not wt-compat).
func treeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "tree",
		Short: "Manage per-issue worktrees",
		Long: "Per-issue worktree management. `add` creates a new worktree from an " +
			"issue URL, `list` enumerates current worktrees, and `rm` removes one.",
	}
	c.AddCommand(treeAddCmd())
	c.AddCommand(treeListCmd())
	c.AddCommand(treeRmCmd())
	return c
}

func treeAddCmd() *cobra.Command {
	var flagIssue, flagToken string
	c := &cobra.Command{
		Use:   "add",
		Short: "Create a new worktree for an issue",
		Long: "Create a new worktree under <workspace.dir>/<repo>/<repo>--feat-issue-<N>-<hex>. " +
			"The stdout format is symphony native (not wt-compatible): two lines, `path=<path>` " +
			"and `branch=<branch>`. Token resolution: --token > SYMPHONY_GH_TOKEN env > daemon socket.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if flagIssue == "" {
				return errors.New("tree add: --issue is required")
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

			path, branch, err := worktree.AddIssueWorktree(cmd.Context(), worktree.AddOptions{
				IssueURL:     flagIssue,
				WorkspaceDir: workspaceDir,
				Token:        token,
			})
			if err != nil {
				return err
			}
			// CLI runs in a separate process from the daemon; recording to
			// bot_issue_worktrees is not possible without an active daemon connection.
			// The daemon startup backfill (#274) will record this worktree on next start.
			slog.WarnContext(cmd.Context(), "tree add: worktree created but not recorded in bot_issue_worktrees; daemon backfill will record it on next start",
				"event", "cli.issue_worktree_no_record",
				"path", path,
			)
			w := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(w, "path=%s\n", path)
			_, _ = fmt.Fprintf(w, "branch=%s\n", branch)
			return nil
		},
	}
	c.Flags().StringVar(&flagIssue, "issue", "", "GitHub issue URL (https://github.com/<owner>/<repo>/issues/<N>)")
	c.Flags().StringVar(&flagToken, "token", "", "GitHub installation token (else SYMPHONY_GH_TOKEN env, else daemon socket)")
	return c
}

func treeListCmd() *cobra.Command {
	var flagRepo string
	c := &cobra.Command{
		Use:   "list",
		Short: "List worktrees in a repository",
		Long: "List worktrees under <workspace.dir>/<repo>/main. Defaults to the current working " +
			"directory's repo when --repo is unspecified.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}
			workspaceDir := config.LoadWorkspaceDir(home)

			repoDir, err := resolveRepoMainDir(workspaceDir, flagRepo)
			if err != nil {
				return err
			}
			infos, err := worktree.List(cmd.Context(), repoDir)
			if err != nil {
				return err
			}
			if len(infos) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "no worktrees")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "PATH\tBRANCH\tHEAD")
			for _, info := range infos {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", info.Path, info.Branch, info.Head)
			}
			return tw.Flush()
		},
	}
	c.Flags().StringVar(&flagRepo, "repo", "", "Repository name (defaults to current dir's repo)")
	return c
}

func treeRmCmd() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "rm <path>",
		Short: "Remove a worktree",
		Long: "Remove the worktree at <path>. The path must sit under <workspace.dir>/<repo>/ " +
			"(any other target is rejected to avoid accidental git worktree removes outside " +
			"symphony's own root). Prompts for confirmation unless -f is passed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := filepath.Abs(args[0])
			if err != nil {
				return fmt.Errorf("resolve path: %w", err)
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("get home dir: %w", err)
			}
			workspaceDir := config.LoadWorkspaceDir(home)
			if !strings.HasPrefix(target, workspaceDir+string(os.PathSeparator)) {
				return fmt.Errorf("tree rm: %s is outside workspace dir %s", target, workspaceDir)
			}

			if !force {
				ok, err := confirmRemove(cmd.InOrStdin(), cmd.OutOrStdout(), target)
				if err != nil {
					return err
				}
				if !ok {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "aborted")
					return nil
				}
			}
			if err := worktree.Remove(cmd.Context(), target); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", target)
			return nil
		},
	}
	c.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation prompt")
	return c
}

// resolveRepoMainDir returns the on-disk path of `<workspaceDir>/<repo>/main`.
// When repo is empty we walk up from the current working directory looking
// for a worktree under workspaceDir — this matches the usual "run from
// inside a worktree" UX so the user can type `symphony tree list` without
// re-stating the repo name they already know.
func resolveRepoMainDir(workspaceDir, repo string) (string, error) {
	if repo != "" {
		return filepath.Join(workspaceDir, repo, "main"), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(cwd, workspaceDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("tree list: cwd %s is outside workspace dir %s — pass --repo to disambiguate", cwd, workspaceDir)
	}
	rel := strings.TrimPrefix(cwd, workspaceDir+string(os.PathSeparator))
	parts := strings.Split(rel, string(os.PathSeparator))
	if len(parts) == 0 || parts[0] == "" {
		return "", fmt.Errorf("tree list: cannot infer repo from %s", cwd)
	}
	return filepath.Join(workspaceDir, parts[0], "main"), nil
}

// confirmRemove prints the prompt and reads one line of stdin. The
// caller decides what to do on false; we treat anything other than an
// exact "y" or "yes" (case-insensitive) as a no so the user has to make
// a positive choice. EOF returns (false, nil) so piping `</dev/null`
// behaves like declining rather than crashing.
func confirmRemove(in io.Reader, out io.Writer, path string) (bool, error) {
	_, _ = fmt.Fprintf(out, "remove worktree %s? [y/N] ", path)
	br := bufio.NewReader(in)
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}
