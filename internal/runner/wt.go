package runner

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// addWorktree runs `~/.config/wt/wt tree add --issue <url>` and returns the
// worktree path and branch name.
// Both values are extracted from the `CD:<path>` and `BRANCH:<name>` lines
// that wt prints on success.
// home is the user's home directory (used to locate the wt binary at ~/.config/wt/wt).
func addWorktree(ctx context.Context, issueURL, home string) (worktreePath, branchName string, err error) {
	wtBin := filepath.Join(home, ".config", "wt", "wt")
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, wtBin, "tree", "add", "--issue", issueURL, "--symlink")
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("wt tree add: %w\n%s", err, buf.String())
	}
	out := buf.String()
	worktreePath = parseWtOutput(out, "CD:")
	branchName = parseWtOutput(out, "BRANCH:")
	if worktreePath == "" {
		return "", "", fmt.Errorf("wt tree add: worktree path not found in output:\n%s", out)
	}
	return worktreePath, branchName, nil
}

// parseWtOutput extracts the value after prefix from a wt output line.
func parseWtOutput(output, prefix string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	return ""
}
