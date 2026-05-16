package runner

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// RefreshMainOriginToken rewrites the origin URL of the main worktree at
// <workspaceDir>/<repo>/main with a fresh GitHub App installation token so
// that subsequent `git fetch origin` from main (used by `wt tree add`) and
// `git push origin` from sandboxed worktrees do not race the token's 1-hour
// TTL.
//
// Interim fix for #98 Phase 1 (wt tree add 経路が main worktree origin に
// 焼かれた失効 token で死ぬ). This whole helper is removed when the
// `internal/worktree` package lands and credential injection switches to
// `http.extraHeader` via a tmp gitconfig file.
//
// Behavior:
//   - token == "": no-op (test/skip)
//   - URL not https://: no-op (SSH 等は触らない)
//   - URL https://: 上書きして `https://x-access-token:<TOKEN>@github.com/<owner>/<repo>.git`
//
// The token is passed to `git remote set-url` via argv, briefly visible to
// `ps`. We accept this for the interim because Phase 1 replaces the
// mechanism entirely.
func RefreshMainOriginToken(ctx context.Context, workspaceDir, owner, repo, token string) error {
	if token == "" {
		return nil
	}
	if workspaceDir == "" || owner == "" || repo == "" {
		return fmt.Errorf("refresh origin: empty arg (workspace=%q owner=%q repo=%q)", workspaceDir, owner, repo)
	}
	mainDir := filepath.Join(workspaceDir, repo, "main")
	out, err := exec.CommandContext(ctx, "git", "-C", mainDir, "remote", "get-url", "origin").Output()
	if err != nil {
		return fmt.Errorf("get origin url for %s: %w", mainDir, err)
	}
	currentURL := strings.TrimSpace(string(out))
	if !strings.HasPrefix(currentURL, "https://") {
		// SSH や file:// 等は手を出さない。運用者の選択を尊重する。
		return nil
	}
	newURL := fmt.Sprintf("https://x-access-token:%s@github.com/%s/%s.git", token, owner, repo)
	if err := exec.CommandContext(ctx, "git", "-C", mainDir, "remote", "set-url", "origin", newURL).Run(); err != nil {
		return fmt.Errorf("set origin url for %s: %w", mainDir, err)
	}
	return nil
}

