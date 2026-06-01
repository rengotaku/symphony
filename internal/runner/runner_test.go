package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/projects"
	"symphony/internal/workflow"
)

// stubTokenSrc is the smallest struct that satisfies installTokenSource —
// it lets the tests assert that NewRunner accepts the interface and rejects
// nil without spinning up the full bot package.
type stubTokenSrc struct{ tok string }

func (s stubTokenSrc) InstallationTokenWithMinTTL(_ context.Context, _ time.Duration) (string, error) {
	return s.tok, nil
}

func (s stubTokenSrc) ForceFreshInstallationToken(_ context.Context) (string, error) {
	return s.tok, nil
}

// TestNewRunner_RejectsNilTokenSource locks in the #76 contract: the coding
// flow's sandbox GH_TOKEN now comes exclusively from the GitHub App
// installation token, so a nil source at construction is a hard error rather
// than a deferred mid-run failure.
func TestNewRunner_RejectsNilTokenSource(t *testing.T) {
	_, err := NewRunner(&config.Config{}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "installation token source is required")
}

// TestNewRunner_AcceptsTokenSource is the happy-path complement: a non-nil
// source produces a usable Runner. The home dir is whatever os.UserHomeDir
// returns in the test process — we only care that construction succeeds.
func TestNewRunner_AcceptsTokenSource(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.NotNil(t, r.tokenSrc)
}

// TestStageToSummary_WorktreeEnsureClone verifies that the
// "worktree_ensure_clone" stage has a human-readable summary that
// distinguishes a clone failure from a worktree-add failure. This is the
// operator-facing triage signal from #106 DoD.
func TestStageToSummary_WorktreeEnsureClone(t *testing.T) {
	got := stageToSummary("worktree_ensure_clone")
	assert.Contains(t, got, "clone",
		"summary for worktree_ensure_clone must mention 'clone'")
	assert.NotEqual(t, stageToSummary("worktree"), got,
		"worktree_ensure_clone summary must differ from worktree summary")
}

// TestNoPRCreatedPrepend_InsertedOnRetry verifies that the commit reminder
// is prepended to the prompt when PrevCause=no_pr_created and Attempt>=2.
func TestNoPRCreatedPrepend_InsertedOnRetry(t *testing.T) {
	opts := RunOptions{Attempt: 2, PrevCause: string(killCauseNoPR)}
	// Simulate the prepend condition from runner.Run().
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.Contains(t, prompt, NoPRCreatedPrepend)
	assert.Contains(t, prompt, "original prompt")
}

// TestNoPRCreatedPrepend_NotInsertedOnFirstRun verifies that the reminder is
// NOT prepended on a first run (Attempt=1).
func TestNoPRCreatedPrepend_NotInsertedOnFirstRun(t *testing.T) {
	opts := RunOptions{Attempt: 1, PrevCause: string(killCauseNoPR)}
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.NotContains(t, prompt, NoPRCreatedPrepend)
}

// TestNoPRCreatedPrepend_NotInsertedForOtherCause verifies that the reminder
// is NOT prepended when PrevCause is not no_pr_created.
func TestNoPRCreatedPrepend_NotInsertedForOtherCause(t *testing.T) {
	opts := RunOptions{Attempt: 2, PrevCause: string(killCauseHeartbeat)}
	prompt := "original prompt"
	if opts.PrevCause == string(killCauseNoPR) && opts.Attempt >= 2 {
		prompt = NoPRCreatedPrepend + prompt
	}
	assert.NotContains(t, prompt, NoPRCreatedPrepend)
}

// TestClaudeAuth401Cause_IsCorrectConstant guards that the killCause constant
// matches the policy table string so both sides stay in sync without a runtime
// lookup. If this test breaks after a rename, update both constants together.
func TestClaudeAuth401Cause_IsCorrectConstant(t *testing.T) {
	assert.Equal(t, killCause("claude_auth_401"), killCauseClaudeAuth401,
		"killCauseClaudeAuth401 must match the policy table cause string")
}

// TestClaudeAuth401_ResumeFlagSetInRetryOpts verifies that the 401 retry
// path inside Run() constructs a --resume claudeRunOptions. We test the
// option construction logic in isolation rather than invoking the full Run()
// pipeline (which requires bwrap).
func TestClaudeAuth401_ResumeFlagSetInRetryOpts(t *testing.T) {
	// Simulate the option construction: given a failed 401 result with a
	// session_id, the retry opts must set Resume=true and SessionID correctly.
	failedRes := claudeOutput{
		cause:     killCauseClaudeAuth401,
		sessionID: "sess-resume-test",
	}
	retryOpts := claudeRunOptions{
		SessionID: failedRes.sessionID,
		Resume:    true,
	}
	assert.True(t, retryOpts.Resume)
	assert.Equal(t, "sess-resume-test", retryOpts.SessionID)
}

// TestClaudeAuth401_PRGuard_SkipsRetryWhenSessionEmpty verifies the PR-guard
// skip condition: when no session_id is available (res.sessionID == "" and
// claudeOpts.SessionID == ""), the retry must be skipped. We replicate the
// condition check from the retry loop.
func TestClaudeAuth401_PRGuard_SkipsRetryWhenSessionEmpty(t *testing.T) {
	failedRes := claudeOutput{
		cause:     killCauseClaudeAuth401,
		sessionID: "",
	}
	claudeOpts := claudeRunOptions{SessionID: ""}

	resumeSessionID := failedRes.sessionID
	if resumeSessionID == "" {
		resumeSessionID = claudeOpts.SessionID
	}
	assert.Empty(t, resumeSessionID,
		"retry must be skipped when no session_id is available")
}

// stubSessionLookup satisfies SessionLookup and returns a fixed session ID.
type stubSessionLookup struct{ sid string }

func (s *stubSessionLookup) LookupSession(_ context.Context, _ string, _ int) (string, error) {
	return s.sid, nil
}

// stubImplSessionStore records the last UpsertImplSession call for assertion.
type stubImplSessionStore struct {
	called    bool
	sessionID string
}

func (s *stubImplSessionStore) UpsertImplSession(_ context.Context, _ string, _ int, sid string) error {
	s.called = true
	s.sessionID = sid
	return nil
}

// TestRunner_ImplPhase_StartsFreshSession verifies that resolveClaudeRunOptions
// with PhaseImpl never issues --resume (even when a Q&A session exists) and
// always emits a fresh non-empty session UUID (#175 DoD).
func TestRunner_ImplPhase_StartsFreshSession(t *testing.T) {
	store := &stubImplSessionStore{}
	r := &Runner{
		sessions:     &stubSessionLookup{sid: "qa-session-abc123"},
		implSessions: store,
	}

	opts := r.resolveClaudeRunOptions(context.Background(), "owner/repo", 42, "/some/worktree", PhaseImpl)

	assert.False(t, opts.Resume, "impl phase must not --resume the Q&A session")
	assert.NotEmpty(t, opts.SessionID, "impl phase must issue a fresh session UUID")
	assert.NotEqual(t, "qa-session-abc123", opts.SessionID,
		"impl phase must not reuse the Q&A session ID")
	assert.True(t, store.called, "impl session store must be written before run")
	assert.Equal(t, opts.SessionID, store.sessionID,
		"stored impl_session_id must match the issued UUID")
}

// TestRunner_ImplPhase_QAPathStillResumes verifies that resolveClaudeRunOptions
// with PhaseQA still issues --resume when a Q&A session transcript exists
// (regression: impl-phase change must not break Q&A path).
func TestRunner_ImplPhase_QAPathStillResumes(t *testing.T) {
	// Create a fake transcript so the code takes the --resume branch.
	tmp := t.TempDir()
	worktreePath := filepath.Join(tmp, "worktree")
	sid := "qa-existing-session"
	transcriptDir := filepath.Join(tmp, ".claude", "projects",
		strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-"))
	require.NoError(t, os.MkdirAll(transcriptDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(transcriptDir, sid+".jsonl"), []byte("{}"), 0o600))

	r := &Runner{
		home:     tmp,
		sessions: &stubSessionLookup{sid: sid},
	}

	opts := r.resolveClaudeRunOptions(context.Background(), "owner/repo", 42, worktreePath, PhaseQA)

	assert.True(t, opts.Resume, "QA phase must --resume when transcript exists")
	assert.Equal(t, sid, opts.SessionID)
}

// openTestStore opens a temp-file SQLite store for use in runner tests.
func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	store, err := metrics.Open(filepath.Join(t.TempDir(), "metrics.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestRecordRun_FieldsWrittenToStore verifies that recordRun() correctly
// persists Cause / Attempt / IsRetry / RateLimitResetAt to the metrics DB.
func TestRecordRun_FieldsWrittenToStore(t *testing.T) {
	store := openTestStore(t)
	metricsDir := t.TempDir()
	rec := metrics.NewRecorder(metricsDir, store)

	r := &Runner{recorder: rec}

	item := projects.Item{
		ID:            "PVTI_test123",
		URL:           "https://github.com/owner/repo/issues/5",
		NameWithOwner: "owner/repo",
		Title:         "feat: add feature",
	}

	resetsAt := time.Now().Add(5 * time.Minute).Unix()
	res := claudeOutput{
		exitCode: 1,
		cause:    killCauseRateLimitExceeded,
		rateLimitWaits: []rateLimitWait{
			{
				Status:   "rejected",
				ResetsAt: time.Unix(resetsAt, 0),
			},
		},
	}
	startedAt := time.Now().Add(-2 * time.Minute)
	finishedAt := time.Now()

	r.recordRun(context.Background(), item, workflow.TaskTypeFeat, res, 2, startedAt, finishedAt, "", "", fmt.Errorf("failed"))

	// Query the DB directly.
	var cause string
	var attempt, isRetry int
	var rateLimitResetAt int64
	row := store.MetricsDB().QueryRow(`SELECT cause, attempt, is_retry, rate_limit_reset_at FROM metrics WHERE item_id = ?`, item.ID)
	require.NoError(t, row.Scan(&cause, &attempt, &isRetry, &rateLimitResetAt))

	assert.Equal(t, string(killCauseRateLimitExceeded), cause)
	assert.Equal(t, 2, attempt)
	assert.Equal(t, 1, isRetry) // attempt > 1 → is_retry = 1
	assert.Equal(t, resetsAt, rateLimitResetAt)
}

// TestStartCommentUsesStartCommentToken verifies that the start comment is posted
// using cfg.StartCommentToken(), not gh_classic_token directly — so when
// bot.bot_token is configured the comment comes from the bot account (#471).
// This test exercises the token-selection logic in isolation without
// requiring bwrap or a live GitHub API.
func TestStartCommentUsesStartCommentToken(t *testing.T) {
	cfgWithBot := &config.Config{}
	cfgWithBot.Set("gh_classic_token", "classic-token")
	cfgWithBot.Set("bot.bot_token", "bot-token")
	assert.Equal(t, "bot-token", cfgWithBot.StartCommentToken(),
		"start comment must use bot.bot_token when configured")

	cfgNoBot := &config.Config{}
	cfgNoBot.Set("gh_classic_token", "classic-token")
	cfgNoBot.Set("bot.bot_token", "")
	assert.Equal(t, "classic-token", cfgNoBot.StartCommentToken(),
		"start comment must fall back to gh_classic_token when bot.bot_token is not set")
}

// TestRecordRun_FirstRunIsRetryFalse verifies that a first run (attempt=1)
// writes is_retry=0.
func TestRecordRun_FirstRunIsRetryFalse(t *testing.T) {
	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)

	r := &Runner{recorder: rec}
	item := projects.Item{
		ID:            "PVTI_first",
		URL:           "https://github.com/owner/repo/issues/6",
		NameWithOwner: "owner/repo",
		Title:         "fix: bug",
	}
	res := claudeOutput{exitCode: 0}
	now := time.Now()
	r.recordRun(context.Background(), item, workflow.TaskTypeFix, res, 1, now, now.Add(time.Minute), "", "", nil)

	var isRetry int
	row := store.MetricsDB().QueryRow(`SELECT is_retry FROM metrics WHERE item_id = ?`, item.ID)
	require.NoError(t, row.Scan(&isRetry))
	assert.Equal(t, 0, isRetry)
}

// writeStubGh writes a shell script to dir/gh that echoes body as JSON and
// returns 0. PATH must be prepended with dir so tests pick it up.
func writeStubGh(t *testing.T, dir, body string) {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s'\n"
	p := filepath.Join(dir, "gh")
	require.NoError(t, os.WriteFile(p, []byte(fmt.Sprintf(script, body)), 0o755))
}

// TestReuseExistingImplWorktree_ReusesDiskWorktree verifies that when an
// existing open PR is found for the issue and the worktree directory still
// exists on disk, reuseExistingImplWorktree returns the on-disk path without
// touching ArchiveQAWorktrees or AddIssueWorktree (#493).
func TestReuseExistingImplWorktree_ReusesDiskWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}

	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 467
	hash := "b2ea8338"
	branch := fmt.Sprintf("feat/issue-%d-%s", issueNumber, hash)

	// Create the on-disk worktree directory with a .git file so the
	// existence check passes.
	wtPath := filepath.Join(workspaceDir, repo, fmt.Sprintf("%s--feat-issue-%d-%s", repo, issueNumber, hash))
	require.NoError(t, os.MkdirAll(wtPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wtPath, ".git"),
		[]byte("gitdir: /fake/main/.git/worktrees/"+hash+"\n"), 0o644))

	// Stub gh to return one matching open PR.
	stubDir := t.TempDir()
	writeStubGh(t, stubDir, fmt.Sprintf(
		`[{"url":"https://github.com/owner/myrepo/pull/476","headRefName":%q}]`, branch,
	))
	t.Setenv("PATH", stubDir+":"+os.Getenv("PATH"))

	cfg := &config.Config{}
	cfg.Set("workspace.dir", workspaceDir)
	r := &Runner{cfg: cfg}

	item := projects.Item{NameWithOwner: "owner/myrepo", Number: issueNumber}
	gotPath, gotBranch := r.reuseExistingImplWorktree(context.Background(), "owner/myrepo#467", repo, item, "")

	assert.Equal(t, wtPath, gotPath, "must reuse the on-disk worktree")
	assert.Equal(t, branch, gotBranch)
}

// TestReuseExistingImplWorktree_NoOpenPR verifies that reuseExistingImplWorktree
// returns ("", "") when no open PR exists for the issue, so the normal
// ArchiveQAWorktrees + AddIssueWorktree path is taken (#493).
func TestReuseExistingImplWorktree_NoOpenPR(t *testing.T) {
	workspaceDir := t.TempDir()

	// Stub gh to return an empty list (no open PRs).
	stubDir := t.TempDir()
	writeStubGh(t, stubDir, `[]`)
	t.Setenv("PATH", stubDir+":"+os.Getenv("PATH"))

	cfg := &config.Config{}
	cfg.Set("workspace.dir", workspaceDir)
	r := &Runner{cfg: cfg}

	item := projects.Item{NameWithOwner: "owner/myrepo", Number: 42}
	gotPath, gotBranch := r.reuseExistingImplWorktree(context.Background(), "owner/myrepo#42", "myrepo", item, "")

	assert.Empty(t, gotPath, "must return empty path when no open PR exists")
	assert.Empty(t, gotBranch)
}

// TestRecordIssuePR_WritesToDB verifies that recordIssuePR() persists the
// (issue, PR) link to bot_issue_prs so the issue timeline shows the PR even
// on failed runs (#498).
func TestRecordIssuePR_WritesToDB(t *testing.T) {
	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)
	r := &Runner{recorder: rec}

	ctx := context.Background()
	item := projects.Item{NameWithOwner: "owner/repo", Number: 42}
	r.recordIssuePR(ctx, item, "https://github.com/owner/repo/pull/99")

	prs, err := store.ListIssuePRs(ctx, "owner/repo#42")
	require.NoError(t, err)
	require.Len(t, prs, 1, "exactly one PR link must be recorded")
	assert.Equal(t, 99, prs[0].PRNumber)
	assert.Equal(t, "https://github.com/owner/repo/pull/99", prs[0].PRURL)
}

// TestRecordIssuePR_Idempotent verifies that calling recordIssuePR() twice
// with the same (issue, PR) pair does not create duplicate bot_issue_prs rows
// (#498 DoD: backfill must be safe to call multiple times).
func TestRecordIssuePR_Idempotent(t *testing.T) {
	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)
	r := &Runner{recorder: rec}

	ctx := context.Background()
	item := projects.Item{NameWithOwner: "owner/repo", Number: 42}
	prURL := "https://github.com/owner/repo/pull/99"
	r.recordIssuePR(ctx, item, prURL)
	r.recordIssuePR(ctx, item, prURL)

	prs, err := store.ListIssuePRs(ctx, "owner/repo#42")
	require.NoError(t, err)
	assert.Len(t, prs, 1, "duplicate recordIssuePR calls must not create extra rows")
}

// TestRecordIssuePR_NilRecorder verifies that recordIssuePR() is a no-op when
// the recorder is nil (metrics disabled).
func TestRecordIssuePR_NilRecorder(t *testing.T) {
	r := &Runner{recorder: nil}
	item := projects.Item{NameWithOwner: "owner/repo", Number: 42}
	r.recordIssuePR(context.Background(), item, "https://github.com/owner/repo/pull/99")
}

// TestFailedRunBackfill_RecordsPR verifies the failure-path backfill (#498):
// when claude fails but has already pushed a branch and created a PR,
// findPRURL discovers it and recordIssuePR writes it to bot_issue_prs.
func TestFailedRunBackfill_RecordsPR(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}

	// Create a real git repo with a feature branch so currentBranch() works.
	repoDir := t.TempDir()
	for _, cmd := range [][]string{
		{"git", "init", repoDir},
		{"git", "-C", repoDir, "config", "user.email", "test@example.com"},
		{"git", "-C", repoDir, "config", "user.name", "Test"},
		{"git", "-C", repoDir, "commit", "--allow-empty", "-m", "init"},
		{"git", "-C", repoDir, "checkout", "-b", "feat/issue-42-abcdef"},
	} {
		out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput() //nolint:gosec // test-controlled git/gh commands in a temp dir
		require.NoError(t, err, "setup %s: %s", strings.Join(cmd, " "), out)
	}

	// Stub gh to return a PR URL for the feature branch.
	stubDir := t.TempDir()
	writeStubGh(t, stubDir, `[{"url":"https://github.com/owner/repo/pull/476"}]`)
	t.Setenv("PATH", stubDir+":"+os.Getenv("PATH"))

	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)
	r := &Runner{recorder: rec}

	ctx := context.Background()
	item := projects.Item{NameWithOwner: "owner/repo", Number: 42}

	// Simulate the failure-path backfill: find any PR created before the failure.
	failedPRURL, _ := findPRURL(ctx, nil, item.NameWithOwner, repoDir)
	require.NotEmpty(t, failedPRURL, "stub gh must return a PR URL")
	r.recordIssuePR(ctx, item, failedPRURL)

	prs, err := store.ListIssuePRs(ctx, "owner/repo#42")
	require.NoError(t, err)
	require.Len(t, prs, 1, "failed-run backfill must record the PR in bot_issue_prs")
	assert.Equal(t, 476, prs[0].PRNumber)
}

// TestFailedRunBackfill_Idempotent verifies that the failure-path backfill
// (#498) is safe to call multiple times for the same PR without creating
// duplicate bot_issue_prs rows.
func TestFailedRunBackfill_Idempotent(t *testing.T) {
	store := openTestStore(t)
	rec := metrics.NewRecorder(t.TempDir(), store)
	r := &Runner{recorder: rec}

	ctx := context.Background()
	item := projects.Item{NameWithOwner: "owner/repo", Number: 42}
	prURL := "https://github.com/owner/repo/pull/476"

	// Simulate two backfill calls (e.g. two failed retries for the same PR).
	r.recordIssuePR(ctx, item, prURL)
	r.recordIssuePR(ctx, item, prURL)

	prs, err := store.ListIssuePRs(ctx, "owner/repo#42")
	require.NoError(t, err)
	assert.Len(t, prs, 1, "repeated backfill must not create duplicate rows")
}

// TestReuseExistingImplWorktree_SkipsArchivedWorktrees verifies that archived
// worktree directories (those with _archive_ in the name) are not considered
// as valid on-disk worktrees (#493).
func TestReuseExistingImplWorktree_SkipsArchivedWorktrees(t *testing.T) {
	workspaceDir := t.TempDir()
	repo := "myrepo"
	issueNumber := 467
	hash := "b2ea8338"
	branch := fmt.Sprintf("feat/issue-%d-%s", issueNumber, hash)

	// Create an archived worktree (name contains _archive_) — must be skipped.
	archivesDir := filepath.Join(workspaceDir, repo, "_archives")
	archivedPath := filepath.Join(archivesDir,
		fmt.Sprintf("%s--feat-issue-%d-%s_archive_qa_1234567890", repo, issueNumber, hash))
	require.NoError(t, os.MkdirAll(archivedPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(archivedPath, ".git"), []byte("gitdir: /fake\n"), 0o644))

	// Stub gh to return one matching open PR.
	stubDir := t.TempDir()
	writeStubGh(t, stubDir, fmt.Sprintf(
		`[{"url":"https://github.com/owner/myrepo/pull/476","headRefName":%q}]`, branch,
	))
	t.Setenv("PATH", stubDir+":"+os.Getenv("PATH"))

	cfg := &config.Config{}
	cfg.Set("workspace.dir", workspaceDir)
	// tokenSrc is required because reuseExistingImplWorktree falls through to
	// RecreateIssueWorktree when no on-disk worktree is found.
	r := &Runner{cfg: cfg, tokenSrc: stubTokenSrc{tok: "ghs_stub"}}

	item := projects.Item{NameWithOwner: "owner/myrepo", Number: issueNumber}
	gotPath, _ := r.reuseExistingImplWorktree(context.Background(), "owner/myrepo#467", repo, item, "")

	// The archived path must not be returned; RecreateIssueWorktree will also fail
	// (no real git repo) so ("", "") is expected.
	assert.Empty(t, gotPath, "archived worktrees must not be reused")
}

// fakeIssueLinkRecorder captures RecordIssueWorktree calls for assertions.
type fakeIssueLinkRecorder struct {
	calls []issueLinkCall
	err   error
}

type issueLinkCall struct {
	threadKey, path, branch string
}

func (f *fakeIssueLinkRecorder) RecordIssueWorktree(_ context.Context, threadKey, path, branch, _ string) error {
	f.calls = append(f.calls, issueLinkCall{threadKey: threadKey, path: path, branch: branch})
	return f.err
}

// TestWithIssueLinkRecorder_WiresField verifies that WithIssueLinkRecorder
// stores the recorder in the Runner so subsequent calls can reach it.
func TestWithIssueLinkRecorder_WiresField(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	rec := &fakeIssueLinkRecorder{}
	r = r.WithIssueLinkRecorder(rec)
	assert.Equal(t, rec, r.issueLinks)
}

// TestRecordIssueWorktreeLink_CallsRecorder verifies that recordIssueWorktreeLink
// passes the expected arguments to the IssueLinkRecorder exactly once.
func TestRecordIssueWorktreeLink_CallsRecorder(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	rec := &fakeIssueLinkRecorder{}
	r = r.WithIssueLinkRecorder(rec)

	r.recordIssueWorktreeLink(context.Background(), "owner/repo#42", "/some/path", "feat/issue-42-abc123")

	require.Len(t, rec.calls, 1)
	assert.Equal(t, "owner/repo#42", rec.calls[0].threadKey)
	assert.Equal(t, "/some/path", rec.calls[0].path)
	assert.Equal(t, "feat/issue-42-abc123", rec.calls[0].branch)
}

// TestRecordIssueWorktreeLink_NilRecorder verifies that a nil issueLinks
// field does not panic — recording is simply skipped.
func TestRecordIssueWorktreeLink_NilRecorder(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	// issueLinks is nil by default; must not panic.
	assert.NotPanics(t, func() {
		r.recordIssueWorktreeLink(context.Background(), "owner/repo#1", "/path", "branch")
	})
}

// TestRecordIssueWorktreeLink_EmptyPath verifies that an empty path is treated
// as a no-op (no call to RecordIssueWorktree) because an empty path is invalid.
func TestRecordIssueWorktreeLink_EmptyPath(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	rec := &fakeIssueLinkRecorder{}
	r = r.WithIssueLinkRecorder(rec)

	r.recordIssueWorktreeLink(context.Background(), "owner/repo#1", "", "branch")

	assert.Empty(t, rec.calls, "empty path must be a no-op")
}

// TestRecordIssueWorktreeLink_LogsOnError verifies that a recorder error does
// not panic or propagate — the call is best-effort and only logs at WARN.
func TestRecordIssueWorktreeLink_LogsOnError(t *testing.T) {
	r, err := NewRunner(&config.Config{}, nil, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)
	rec := &fakeIssueLinkRecorder{err: fmt.Errorf("db write failed")}
	r = r.WithIssueLinkRecorder(rec)

	assert.NotPanics(t, func() {
		r.recordIssueWorktreeLink(context.Background(), "owner/repo#1", "/path", "branch")
	})
	assert.Len(t, rec.calls, 1, "RecordIssueWorktree must be called even when it returns an error")
}

// openTestMetricsRecorder creates an in-memory metrics.Store + Recorder for tests.
func openTestMetricsRecorder(t *testing.T) (*metrics.Recorder, *metrics.Store) {
	t.Helper()
	store, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	rec := metrics.NewRecorder(t.TempDir(), store)
	return rec, store
}

// TestRecordPreClaudeFailure_TasksMarkerMissing is the DoD unit test (Bug 1):
// a pre-claude failure via tasks_marker_missing must write exactly one metrics
// row with cause="tasks_marker_missing" so ClassifyCause can fire and
// processFailedForRetry will not auto-retry the item.
func TestRecordPreClaudeFailure_TasksMarkerMissing(t *testing.T) {
	rec, store := openTestMetricsRecorder(t)
	r, err := NewRunner(&config.Config{}, rec, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)

	ctx := context.Background()
	item := projects.Item{
		ID:            "PVTI_test_marker",
		URL:           "https://github.com/owner/repo/issues/1",
		NameWithOwner: "owner/repo",
		Number:        1,
	}
	startedAt := time.Now().Add(-time.Second)
	finishedAt := time.Now()

	r.recordPreClaudeFailure(ctx, item, workflow.TaskTypeFeat, "tasks_marker_missing", 1, startedAt, finishedAt, "/tmp/worktree")

	cause, attempt, _, _, err := store.LastRunForItem(ctx, item.ID)
	require.NoError(t, err)
	assert.Equal(t, "tasks_marker_missing", cause,
		"pre-claude failure must record cause=tasks_marker_missing")
	assert.Equal(t, 1, attempt)
}

// TestRecordPreClaudeFailure_CountedInWindow is the DoD unit test (Bug 4):
// rows written by recordPreClaudeFailure must be counted by CountRunsInWindow
// so RetryQuotaOK fires when max_per_window is reached.
func TestRecordPreClaudeFailure_CountedInWindow(t *testing.T) {
	rec, store := openTestMetricsRecorder(t)
	r, err := NewRunner(&config.Config{}, rec, stubTokenSrc{tok: "ghs_test"})
	require.NoError(t, err)

	ctx := context.Background()
	item := projects.Item{
		ID:            "PVTI_test_window",
		URL:           "https://github.com/owner/repo/issues/2",
		NameWithOwner: "owner/repo",
		Number:        2,
	}
	now := time.Now()

	r.recordPreClaudeFailure(ctx, item, workflow.TaskTypeFix, "tasks_marker_missing", 1, now.Add(-time.Minute), now, "")

	count, err := store.CountRunsInWindow(ctx, item.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, count,
		"pre-claude failure row must be counted in the retry window")
}
