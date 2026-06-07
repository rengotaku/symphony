package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"symphony/internal/config"
	"symphony/internal/worktree"
)

const (
	minPRBodyLen             = 200
	defaultMaxRepairAttempts = 3
	prBodyRepairTimeout      = 3 * time.Minute
)

// requiredPRSections are the markdown headings that must be present in a PR body.
var requiredPRSections = []string{
	"## 概要",
	"## 関連 Issue",
	"## 動作確認手順",
	"## テスト",
}

// PRBodyRepairStore persists per-PR repair attempt counts so the loop guard
// survives daemon restarts.
type PRBodyRepairStore interface {
	GetPRBodyRepairAttempts(ctx context.Context, repoWithOwner string, prNumber int) (int, error)
	IncrementPRBodyRepairAttempts(ctx context.Context, repoWithOwner string, prNumber int) (int, error)
}

// PRBodyCheckerDispatcher checks PR body sufficiency and triggers repair when
// an open In Review PR has an insufficient body.
type PRBodyCheckerDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// PRBodyChecker implements PRBodyCheckerDispatcher. For each In Review project
// item it:
//  1. Fetches the linked PR body from the GitHub REST API.
//  2. Validates the body deterministically (required sections, min length,
//     checkbox completeness check).
//  3. When the body is insufficient and the per-PR repair attempt count is
//     below the limit, finds the existing feat/issue-<N>-* worktree and runs
//     claude -p to generate a new body.
//  4. Applies the new body via `gh pr edit --body-file`.
//  5. Tracks attempt counts per PR in PRBodyRepairStore to enforce an upper
//     bound (default: 3 attempts) and prevent infinite repair loops.
type PRBodyChecker struct {
	cfg          *config.Config
	hc           *http.Client
	issuePRs     IssuePRLister
	store        PRBodyRepairStore
	workspaceDir string
	maxAttempts  int

	// runClaude and applyPRBody are broken out as fields so tests can inject
	// stubs without needing a real claude binary or gh CLI.
	runClaude   func(ctx context.Context, worktreePath, prompt string) (string, error)
	applyPRBody func(ctx context.Context, repoWithOwner string, prNumber int, body string) error
}

// NewPRBodyChecker constructs a PRBodyChecker. workspaceDir is the resolved
// worktree root (e.g. ~/Workspace). Uses the classic GitHub token from cfg
// for REST API reads and defaultMaxRepairAttempts as the repair limit.
func NewPRBodyChecker(cfg *config.Config, issuePRs IssuePRLister, store PRBodyRepairStore, workspaceDir string) *PRBodyChecker {
	c := &PRBodyChecker{
		cfg:          cfg,
		hc:           &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}},
		issuePRs:     issuePRs,
		store:        store,
		workspaceDir: workspaceDir,
		maxAttempts:  defaultMaxRepairAttempts,
	}
	c.runClaude = c.runClaudeImpl
	c.applyPRBody = c.applyPRBodyImpl
	return c
}

// Dispatch implements PRBodyCheckerDispatcher.
func (c *PRBodyChecker) Dispatch(ctx context.Context, item Item) error {
	if item.StatusOptionID != config.StatusInReview {
		return nil
	}

	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("pr_body_checker: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	prNumbers, err := c.issuePRs.ListIssuePRsByThread(ctx, item.Thread.String())
	if err != nil {
		return fmt.Errorf("pr_body_checker: list PRs for %s: %w", item.Thread.String(), err)
	}
	if len(prNumbers) == 0 {
		slog.DebugContext(ctx, "pr_body_checker: no linked PRs, skipping",
			"thread", item.Thread.String())
		return nil
	}

	// Check the most recent PR.
	prNumber := prNumbers[len(prNumbers)-1]
	return c.checkAndRepair(ctx, owner, repo, item.Thread.Number, prNumber)
}

// ghFullPR is the subset of the GitHub PR REST response needed by this checker.
type ghFullPR struct {
	Number int    `json:"number"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
}

func (c *PRBodyChecker) fetchPRBody(ctx context.Context, owner, repo string, prNumber int) (*ghFullPR, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d", owner, repo, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d: %s", resp.StatusCode, body)
	}
	var pr ghFullPR
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &pr, nil
}

// checkAndRepair orchestrates the check-and-repair cycle for one PR.
func (c *PRBodyChecker) checkAndRepair(ctx context.Context, owner, repo string, issueNumber, prNumber int) error {
	repoWithOwner := owner + "/" + repo

	pr, err := c.fetchPRBody(ctx, owner, repo, prNumber)
	if err != nil {
		return fmt.Errorf("pr_body_checker: fetch PR %s#%d: %w", repoWithOwner, prNumber, err)
	}

	// Skip closed and draft PRs.
	if pr.State != "open" || pr.Draft {
		slog.DebugContext(ctx, "pr_body_checker: PR is not open/non-draft, skipping",
			"repo", repoWithOwner, "pr", prNumber, "state", pr.State, "draft", pr.Draft)
		return nil
	}

	insufficient, reasons := validatePRBody(pr.Body)
	if !insufficient {
		slog.DebugContext(ctx, "pr_body_checker: PR body is sufficient, skipping",
			"repo", repoWithOwner, "pr", prNumber)
		return nil
	}

	attempts, err := c.store.GetPRBodyRepairAttempts(ctx, repoWithOwner, prNumber)
	if err != nil {
		return fmt.Errorf("pr_body_checker: get attempt count for %s#%d: %w", repoWithOwner, prNumber, err)
	}
	if attempts >= c.maxAttempts {
		slog.WarnContext(ctx, "pr_body_checker: max repair attempts reached, skipping",
			"repo", repoWithOwner, "pr", prNumber,
			"attempts", attempts, "max", c.maxAttempts,
			"event", "bot.pr_body_checker.max_attempts")
		return nil
	}

	slog.InfoContext(ctx, "pr_body_checker: PR body insufficient, attempting repair",
		"repo", repoWithOwner, "pr", prNumber,
		"attempt", attempts+1, "max", c.maxAttempts,
		"reasons", reasons, "event", "bot.pr_body_checker.repair_start")

	worktreePath, err := c.findWorktree(owner, repo, issueNumber)
	if err != nil {
		// Worktree not found is non-fatal: skip this PR (spec: reuse-only, never create new).
		slog.WarnContext(ctx, "pr_body_checker: worktree not found, skipping",
			"repo", repoWithOwner, "issue", issueNumber, "pr", prNumber, "error", err,
			"event", "bot.pr_body_checker.worktree_not_found")
		return nil
	}

	prompt := buildRepairPrompt(pr.Body, reasons)
	newBody, claudeErr := c.runClaude(ctx, worktreePath, prompt)
	if claudeErr != nil {
		// Increment attempt counter even on Claude failure to bound retries.
		_, _ = c.store.IncrementPRBodyRepairAttempts(ctx, repoWithOwner, prNumber)
		return fmt.Errorf("pr_body_checker: rewrite body for %s#%d: %w", repoWithOwner, prNumber, claudeErr)
	}

	if applyErr := c.applyPRBody(ctx, repoWithOwner, prNumber, newBody); applyErr != nil {
		_, _ = c.store.IncrementPRBodyRepairAttempts(ctx, repoWithOwner, prNumber)
		return fmt.Errorf("pr_body_checker: apply body for %s#%d: %w", repoWithOwner, prNumber, applyErr)
	}

	newAttempts, _ := c.store.IncrementPRBodyRepairAttempts(ctx, repoWithOwner, prNumber)
	slog.InfoContext(ctx, "pr_body_checker: PR body repaired successfully",
		"repo", repoWithOwner, "pr", prNumber, "attempts", newAttempts,
		"event", "bot.pr_body_checker.repaired")
	return nil
}

// findWorktree returns the path of the existing feat/issue-<N>-* worktree for
// the given issue. Returns an error when no active (non-archived) worktree is
// found. Per spec, new worktrees are never created — only existing ones reused.
func (c *PRBodyChecker) findWorktree(owner, repo string, issueNumber int) (string, error) {
	pattern := filepath.Join(c.workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-*", repo, issueNumber))
	matches, _ := filepath.Glob(pattern)
	for _, p := range matches {
		if worktree.IsArchivedWorktreePath(p) {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(p, ".git")); statErr == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no active worktree for %s/%s issue #%d (pattern: %s)",
		owner, repo, issueNumber, pattern)
}

// runClaudeImpl is the production claude -p runner. It executes claude -p in
// the worktree directory with the given prompt on stdin and returns stdout.
func (c *PRBodyChecker) runClaudeImpl(ctx context.Context, worktreePath, prompt string) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, prBodyRepairTimeout)
	defer cancel()

	// pr_body_checker always uses bypassPermissions: no Issue context is
	// available here (#624 scope: bypassPermissions fixed).
	cmd := exec.CommandContext(rctx, "claude", "-p", "--dangerously-skip-permissions") //nolint:gosec // args are static, no user input
	cmd.Dir = worktreePath
	cmd.Stdin = strings.NewReader(prompt)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("claude -p failed: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}
	newBody := strings.TrimSpace(stdout.String())
	if newBody == "" {
		return "", fmt.Errorf("claude -p produced empty output")
	}
	return newBody, nil
}

// applyPRBodyImpl is the production gh pr edit runner. It writes body to a
// temp file and calls `gh pr edit <n> --repo <r> --body-file <tmp>`.
func (c *PRBodyChecker) applyPRBodyImpl(ctx context.Context, repoWithOwner string, prNumber int, body string) error {
	tmp, err := os.CreateTemp("", "pr-body-repair-*.md")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	if _, err := tmp.WriteString(body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	editCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := exec.CommandContext(editCtx, "gh", "pr", "edit", //nolint:gosec // args validated above, no user input
		strconv.Itoa(prNumber),
		"--repo", repoWithOwner,
		"--body-file", tmp.Name(),
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("gh pr edit: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// buildRepairPrompt constructs the claude -p prompt for PR body rewriting.
func buildRepairPrompt(currentBody string, reasons []string) string {
	var sb strings.Builder
	sb.WriteString("あなたは GitHub PR の本文を改善するタスクを担当しています。\n\n")
	sb.WriteString("## 現在の PR 本文（不十分）\n\n```\n")
	sb.WriteString(currentBody)
	sb.WriteString("\n```\n\n## 問題点\n\n")
	for _, r := range reasons {
		sb.WriteString("- ")
		sb.WriteString(r)
		sb.WriteString("\n")
	}
	sb.WriteString("\n## 指示\n\n")
	sb.WriteString("以下のすべてのセクションを含む改善した PR 本文を書いてください:\n\n")
	sb.WriteString("1. `## 概要` — このブランチで何を実装したか（1〜3行）\n")
	sb.WriteString("2. `## 関連 Issue` — `Refs: #親issue番号` と `Closes: #sub-issue番号`\n")
	sb.WriteString("3. `## Affects` — 他の sub-issue への影響（なければ「なし」）\n")
	sb.WriteString("4. `## 変更タイプ` — 適切な項目に `[x]` を付ける\n")
	sb.WriteString("5. `## 動作確認手順（ローカル起動）` — 実際に確認できる手順\n")
	sb.WriteString("6. `## テスト` — `make ci` PASS とユニットテスト追加の確認チェックボックス\n")
	sb.WriteString("7. `## チェックリスト` — 各項目を確認して `[x]` または N/A\n\n")
	sb.WriteString("`git log --oneline -10` と `git diff main...HEAD --stat` の出力を\n")
	sb.WriteString("参考にして変更内容を把握し、正確な本文を書いてください。\n\n")
	sb.WriteString("**PR 本文のみを出力してください。説明や前置きは一切不要です。**\n")
	return sb.String()
}

// validatePRBody checks whether a PR body meets the minimum quality bar.
// A body is insufficient when any of the required sections are missing, the
// body is shorter than minPRBodyLen runes, or all checkboxes are unchecked.
// Returns insufficient=true and a non-empty reasons slice when checks fail.
func validatePRBody(body string) (insufficient bool, reasons []string) {
	if len([]rune(body)) < minPRBodyLen {
		reasons = append(reasons, fmt.Sprintf(
			"本文が短すぎます（%d文字、最低%d文字必要）", len([]rune(body)), minPRBodyLen))
	}

	for _, sec := range requiredPRSections {
		if !strings.Contains(body, sec) {
			reasons = append(reasons, fmt.Sprintf("必須セクション「%s」が見つかりません", sec))
		}
	}

	total, checked := countCheckboxes(body)
	if total > 0 && checked == 0 {
		reasons = append(reasons, "チェックボックスが全て未チェックです（テンプレートそのままの可能性があります）")
	}

	return len(reasons) > 0, reasons
}

// countCheckboxes counts unchecked (- [ ]) and checked (- [x]/- [X]) markdown
// checkbox lines. Both `- ` and `* ` list markers are recognised.
func countCheckboxes(body string) (total, checked int) {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "- [ ]"), strings.HasPrefix(trimmed, "* [ ]"):
			total++
		case strings.HasPrefix(trimmed, "- [x]"), strings.HasPrefix(trimmed, "- [X]"),
			strings.HasPrefix(trimmed, "* [x]"), strings.HasPrefix(trimmed, "* [X]"):
			total++
			checked++
		}
	}
	return total, checked
}
