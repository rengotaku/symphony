package bot

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// dirtyWorktreeFooterMaxLines caps how many `git diff --stat` lines we
// paste into a reply footer. The footer is a hint that claude forgot to
// commit something — a 4-file change is plenty to surface the problem;
// a 200-file diff dump would crowd out the actual reply text and just
// noise the PR thread.
const dirtyWorktreeFooterMaxLines = 25

// dirtyWorktreeFooter inspects worktreePath and returns a non-empty
// string when the worktree has uncommitted changes — staged, unstaged,
// or untracked. The string is meant to be appended verbatim to a bot
// reply so the human sees that claude edited but never committed
// (#264 decision 3).
//
// Empty return means "clean working tree, nothing to add". The function
// never returns an error: detection is best-effort, and a missing
// `git` / unreadable worktree silently degrades to "no footer" rather
// than scaring the user with a tool-execution warning.
func dirtyWorktreeFooter(ctx context.Context, worktreePath string) string {
	if worktreePath == "" {
		return ""
	}
	if !worktreeHasChanges(ctx, worktreePath) {
		return ""
	}
	stat := worktreeDiffStat(ctx, worktreePath)
	return buildDirtyWorktreeFooter(stat)
}

// worktreeHasChanges returns true when `git status --porcelain` shows
// at least one entry. `--porcelain` is stable across git versions so
// even a one-character output (e.g. ` M file.go\n`) is a positive
// signal.
func worktreeHasChanges(ctx context.Context, worktreePath string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "status", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}

// worktreeDiffStat returns the combined `git diff HEAD --stat` text for
// tracked changes (staged + unstaged) at worktreePath. Untracked files
// are not included in `--stat` by design (`git diff` ignores them); the
// caller already established via worktreeHasChanges that something is
// dirty, so an empty stat here means "only untracked files" and the
// caller still appends the footer with a placeholder line.
func worktreeDiffStat(ctx context.Context, worktreePath string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "diff", "HEAD", "--stat")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// buildDirtyWorktreeFooter renders the user-facing footer. The text is
// Japanese to match the bot's existing reply language. The footer is
// wrapped in a markdown <details> so it does not dominate the comment
// preview while still being one click away on the thread.
func buildDirtyWorktreeFooter(stat string) string {
	body := stat
	if body == "" {
		body = "(tracked file diff は空: untracked file のみ。 `git status` を参照)"
	} else {
		body = truncateDiffStat(body, dirtyWorktreeFooterMaxLines)
	}
	return fmt.Sprintf(
		"\n\n---\n"+
			"<details><summary>⚠️ worktree に未コミットの編集が残っています (`git diff --stat`)</summary>\n\n"+
			"```\n%s\n```\n\n"+
			"次回 mention するときに claude へ「上の編集を commit + push してください」と"+
			"伝えると PR HEAD に反映されます。\n"+
			"</details>",
		body,
	)
}

// truncateDiffStat keeps at most maxLines from the body and replaces the
// rest with a single `(... N lines omitted)` placeholder. Returns the
// untouched body when the line count is already within bounds.
func truncateDiffStat(body string, maxLines int) string {
	lines := strings.Split(body, "\n")
	if len(lines) <= maxLines {
		return body
	}
	omitted := len(lines) - maxLines
	kept := append([]string(nil), lines[:maxLines]...)
	kept = append(kept, fmt.Sprintf("(... %d lines omitted)", omitted))
	return strings.Join(kept, "\n")
}
