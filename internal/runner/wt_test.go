package runner

import (
	"testing"
)

func TestParseWtOutput_WorktreePath(t *testing.T) {
	output := "📡 GitHub Issue を取得中...\n⏳ worktree を作成中...\nworktree:   /home/user/repos/proj--feat-issue-42-abc12345\n✅ 作成完了: /home/user/repos/proj--feat-issue-42-abc12345\nCD:/home/user/repos/proj--feat-issue-42-abc12345\nBRANCH:feat/issue-42-abc12345\n"

	got := parseWtOutput(output, "CD:")
	if got != "/home/user/repos/proj--feat-issue-42-abc12345" {
		t.Errorf("expected path, got %q", got)
	}
}

func TestParseWtOutput_BranchName(t *testing.T) {
	output := "CD:/home/user/repos/proj--feat-issue-42-abc12345\nBRANCH:feat/issue-42-abc12345\n"

	got := parseWtOutput(output, "BRANCH:")
	if got != "feat/issue-42-abc12345" {
		t.Errorf("expected feat/issue-42-abc12345, got %q", got)
	}
}

func TestParseWtOutput_NotFound(t *testing.T) {
	output := "error: issue が取得できません\n"
	got := parseWtOutput(output, "CD:")
	if got != "" {
		t.Errorf("expected empty string, got %q", got)
	}
}
