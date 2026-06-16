package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"

	"symphony/internal/runner"
	"symphony/internal/runner/pool"
	"symphony/internal/worktree"
)

// gitExecutor runs `git <args...>` in workdir and returns combined stdout+
// stderr alongside any error. The default implementation shells out to the
// host `git` binary; tests inject a fake to avoid touching real worktrees.
//
// The handler intentionally uses combined output: `git` writes progress to
// stderr even on success, and the comment we post on failure must carry the
// real error text from the relevant stream.
type gitExecutor func(ctx context.Context, workdir string, args ...string) (string, error)

// defaultGitExec is the production gitExecutor. It captures combined stdout
// and stderr so failure messages can be surfaced verbatim into the GitHub
// comment.
func defaultGitExec(ctx context.Context, workdir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = workdir
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

// gitExec is the package-level seam tests overwrite. Keeping it as a var
// (not a Dispatcher field) keeps the public DispatcherDeps shape unchanged
// — codereset is a host-side side effect that doesn't deserve its own
// dependency slot in the dispatcher struct.
var gitExec gitExecutor = defaultGitExec

// worktreeFetch is the package-level seam for the auth-bearing fetch step
// of `/codereset`. Production routes through internal/worktree so the
// installation token rides as an `http.extraHeader` (#102). Tests swap a
// fake to assert the dispatcher minted a token and passed the right
// repoDir / branch without shelling out.
var worktreeFetch = worktree.Fetch

// handleCodereset executes `/codereset` per #78: resolve the worktree for
// the thread, fetch the resolved base branch from origin, hard-reset the
// working tree to that ref, then nuke everything `git clean -fdx` finds.
// Success and failure are both posted as a comment on the source surface
// so the user always gets feedback.
//
// Host-side only: the spec forbids spawning a sandbox or invoking claude
// (やってはいけないこと #1). We just run `git` directly.
//
// Base branch resolution is dynamic via
// `git symbolic-ref refs/remotes/origin/HEAD --short` — hardcoding `main`
// would break `master`-default repos (やってはいけないこと #5). For PR
// worktrees the same call returns whichever branch the symphony runner
// fetched as origin/HEAD when the worktree was created; that may differ
// from the PR's actual baseRefName (e.g. an integration branch), but
// resetting to the worktree's own origin/HEAD is the conservative choice
// — it brings the tree to a known-clean state without guessing at PR
// metadata the dispatcher does not currently carry.
func (d *Dispatcher) handleCodereset(ctx context.Context, ev MentionEvent) error {
	if d.worktrees == nil || d.poster == nil {
		return errors.New("dispatcher: missing dependencies for codereset (worktrees/poster)")
	}

	// Mint the installation token up-front: codereset's `git fetch origin`
	// runs from the per-issue worktree which inherits its origin URL from
	// the clean HTTPS URL the worktree subsystem set at clone time (#102 —
	// no token baked into the URL). The token must therefore ride as an
	// `http.extraHeader` for the fetch step. TokenSource omitted in tests
	// degrades to ambient git auth.
	var fetchToken string
	if d.tokenSource != nil {
		tok, mintErr := d.tokenSource.InstallationTokenWithMinTTL(ctx, botWorktreeTokenMinTTL)
		if mintErr != nil {
			d.postCoderesetFailure(ctx, ev, "", "installation token mint", mintErr, "")
			return fmt.Errorf("codereset install token mint %s: %w", ev.Thread.String(), mintErr)
		}
		fetchToken = tok
	}

	worktreePath, err := d.worktrees.Resolve(ctx, ev.Thread, ev.ItemStatusOptionID, fetchToken)
	if err != nil {
		d.postCoderesetFailure(ctx, ev, "", "worktree resolve", err, "")
		return fmt.Errorf("codereset worktree resolve %s: %w", ev.Thread.String(), err)
	}

	base, out, err := resolveBaseBranch(ctx, worktreePath)
	if err != nil {
		d.postCoderesetFailure(ctx, ev, worktreePath, "base branch resolve", err, out)
		return fmt.Errorf("codereset base resolve %s: %w", ev.Thread.String(), err)
	}

	if err := worktreeFetch(ctx, worktreePath, base, fetchToken); err != nil {
		d.postCoderesetFailure(ctx, ev, worktreePath, fmt.Sprintf("git fetch origin %s", base), err, err.Error())
		return fmt.Errorf("codereset fetch %s: %w", ev.Thread.String(), err)
	}

	if out, err := gitExec(ctx, worktreePath, "reset", "--hard", "origin/"+base); err != nil {
		d.postCoderesetFailure(ctx, ev, worktreePath, fmt.Sprintf("git reset --hard origin/%s", base), err, out)
		return fmt.Errorf("codereset reset %s: %w", ev.Thread.String(), err)
	}

	if out, err := gitExec(ctx, worktreePath, "clean", "-fdx"); err != nil {
		d.postCoderesetFailure(ctx, ev, worktreePath, "git clean -fdx", err, out)
		return fmt.Errorf("codereset clean %s: %w", ev.Thread.String(), err)
	}

	body := runner.FormatReplyTo(formatCoderesetSuccess(ev.AuthorLogin, worktreePath, base), ev.HTMLURL)
	if err := d.poster.Post(ctx, ev.ResolvedSource(), body); err != nil {
		slog.WarnContext(ctx, "bot codereset: success notice post failed",
			"thread", ev.Thread.String(), "error", err)
		return fmt.Errorf("codereset success post %s: %w", ev.Thread.String(), err)
	}
	slog.InfoContext(ctx, "bot codereset: completed",
		"thread", ev.Thread.String(),
		"comment_id", ev.CommentID,
		"author", ev.AuthorLogin,
		"worktree", worktreePath,
		"base", base,
	)
	return nil
}

// resolveBaseBranch returns the short ref `origin/HEAD` points at — e.g.
// "main" or "master". The dynamic lookup is the answer to #78
// やってはいけないこと #5 ("base branch を hardcoded で `main` にしない");
// it lets the same handler serve both `main`-default and `master`-default
// repos without configuration.
func resolveBaseBranch(ctx context.Context, worktreePath string) (base, output string, err error) {
	output, err = gitExec(ctx, worktreePath, "symbolic-ref", "refs/remotes/origin/HEAD", "--short")
	if err != nil {
		return "", output, err
	}
	// `symbolic-ref --short` returns "origin/main" — strip the "origin/"
	// prefix so callers can re-prepend it (keeps fetch / reset call sites
	// symmetric and obvious).
	ref := strings.TrimPrefix(strings.TrimSpace(output), "origin/")
	if ref == "" {
		return "", output, fmt.Errorf("empty base branch from symbolic-ref")
	}
	return ref, output, nil
}

// formatCoderesetSuccess builds the success comment body. The format
// mirrors the example in #78 ("`<author> /codereset 完了: <path> を
// origin/<base> にリセットしました") so the author can scan the thread
// and tell at a glance which worktree got nuked.
func formatCoderesetSuccess(author, worktreePath, base string) string {
	var b strings.Builder
	if author != "" {
		b.WriteString("@")
		b.WriteString(author)
		b.WriteString(" ")
	}
	b.WriteString("`/codereset` 完了: `")
	b.WriteString(worktreePath)
	b.WriteString("` を `origin/")
	b.WriteString(base)
	b.WriteString("` にリセットしました。")
	return b.String()
}

// postCoderesetFailure surfaces the failure cause back to the user. The
// post is best-effort; we already log the error in the caller. Including
// the git output (truncated) helps the user see whether the failure was a
// missing remote, a permission issue, or a busy worktree.
func (d *Dispatcher) postCoderesetFailure(ctx context.Context, ev MentionEvent, worktreePath, stage string, cause error, output string) {
	slog.WarnContext(ctx, "bot codereset: stage failed",
		"thread", ev.Thread.String(),
		"stage", stage,
		"worktree", worktreePath,
		"error", cause)
	if d.poster == nil {
		return
	}
	body := runner.FormatReplyTo(formatCoderesetFailure(ev.AuthorLogin, worktreePath, stage, cause, output), ev.HTMLURL)
	if err := d.poster.Post(ctx, ev.ResolvedSource(), body); err != nil {
		slog.WarnContext(ctx, "bot codereset: failure notice post failed",
			"thread", ev.Thread.String(), "error", err)
	}
}

// handleClear resets the thread's Claude session (#326) so the next mention
// starts a blank conversation rather than resuming the old one. When a pool
// process is running for this thread it is also destroyed so the pool
// cold-starts on the next turn — otherwise the long-running process would
// continue the old conversation regardless of the DB reset.
//
// Host-side only: no sandbox, no claude invocation, no guard/cost-cap
// accounting (same policy as /codereset).
func (d *Dispatcher) handleClear(ctx context.Context, ev MentionEvent) error {
	if d.poster == nil {
		return errors.New("dispatcher: missing poster for clear")
	}

	if d.sessionClearer != nil {
		if err := d.sessionClearer.ClearSession(ctx, ev.Thread); err != nil {
			slog.WarnContext(ctx, "bot clear: session clear failed",
				"thread", ev.Thread.String(), "error", err)
			body := runner.FormatReplyTo(formatClearFailure(ev.AuthorLogin, err), ev.HTMLURL)
			if postErr := d.poster.Post(ctx, ev.ResolvedSource(), body); postErr != nil {
				slog.WarnContext(ctx, "bot clear: failure notice post failed",
					"thread", ev.Thread.String(), "error", postErr)
			}
			return fmt.Errorf("clear session %s: %w", ev.Thread.String(), err)
		}
	}

	// Best-effort pool teardown: destroy both phases so the long-running
	// process picks up the new session on its next turn rather than carrying
	// the stale conversation history.
	if d.pool != nil {
		owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
		if ok {
			for _, phase := range []pool.Phase{pool.PhaseQA, pool.PhaseReview} {
				d.pool.Destroy(ctx, pool.Key{
					Owner:       owner,
					Repo:        repo,
					IssueNumber: ev.Thread.Number,
					Phase:       phase,
				}, "clear")
			}
		}
	}

	body := runner.FormatReplyTo(formatClearSuccess(ev.AuthorLogin), ev.HTMLURL)
	if err := d.poster.Post(ctx, ev.ResolvedSource(), body); err != nil {
		slog.WarnContext(ctx, "bot clear: success notice post failed",
			"thread", ev.Thread.String(), "error", err)
		return fmt.Errorf("clear success post %s: %w", ev.Thread.String(), err)
	}
	slog.InfoContext(ctx, "bot clear: completed",
		"thread", ev.Thread.String(),
		"comment_id", ev.CommentID,
		"author", ev.AuthorLogin,
	)
	return nil
}

// formatClearSuccess builds the success comment for /clear.
func formatClearSuccess(author string) string {
	var b strings.Builder
	if author != "" {
		b.WriteString("@")
		b.WriteString(author)
		b.WriteString(" ")
	}
	b.WriteString("`/clear` 完了: セッション履歴をリセットしました。次のメッセージから新しい会話が始まります。")
	return b.String()
}

// formatClearFailure builds the failure comment for /clear.
func formatClearFailure(author string, cause error) string {
	var b strings.Builder
	if author != "" {
		b.WriteString("@")
		b.WriteString(author)
		b.WriteString(" ")
	}
	b.WriteString("`/clear` 失敗: ")
	b.WriteString(cause.Error())
	return b.String()
}

// formatCoderesetFailure renders the user-facing failure comment. The git
// output is fenced with ```text so multiline / non-ascii bytes do not
// break GitHub markdown rendering. Output is truncated at a generous cap
// because a runaway `git clean` could in theory emit thousands of lines.
func formatCoderesetFailure(author, worktreePath, stage string, cause error, output string) string {
	const maxOutput = 4000
	trimmed := strings.TrimSpace(output)
	if len(trimmed) > maxOutput {
		trimmed = trimmed[:maxOutput] + "\n... (truncated)"
	}

	var b strings.Builder
	if author != "" {
		b.WriteString("@")
		b.WriteString(author)
		b.WriteString(" ")
	}
	b.WriteString("`/codereset` 失敗 (`")
	b.WriteString(stage)
	b.WriteString("`)")
	if worktreePath != "" {
		b.WriteString(": `")
		b.WriteString(worktreePath)
		b.WriteString("`")
	}
	b.WriteString("\n\n")
	b.WriteString("エラー: ")
	b.WriteString(cause.Error())
	b.WriteString("\n")
	if trimmed != "" {
		b.WriteString("\n```text\n")
		b.WriteString(trimmed)
		b.WriteString("\n```\n")
	}
	return b.String()
}

// handleClarify routes the /clarify slash command to the ClarifyDispatcher.
// #410: host-side only path — no guard / cost-cap.
func (d *Dispatcher) handleClarify(ctx context.Context, ev MentionEvent) error {
	if d.clarifyDispatcher == nil {
		err := fmt.Errorf("clarify dispatcher not configured")
		d.postFallback(ctx, ev, "clarify dispatch", err, "")
		return fmt.Errorf("clarify %s: %w", ev.Thread.String(), err)
	}
	return d.clarifyDispatcher.Dispatch(ctx, ev)
}

// handleNIssue routes the /nissue slash command to the NissueDispatcher.
// #464: host-side orchestration only — no guard / cost-cap accounting.
func (d *Dispatcher) handleNIssue(ctx context.Context, ev MentionEvent) error {
	if d.nissueDispatcher == nil {
		err := fmt.Errorf("nissue dispatcher not configured")
		d.postFallback(ctx, ev, "nissue dispatch", err, "")
		return fmt.Errorf("nissue %s: %w", ev.Thread.String(), err)
	}
	return d.nissueDispatcher.Dispatch(ctx, ev)
}
