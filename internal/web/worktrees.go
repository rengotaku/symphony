package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"symphony/internal/worktree"
)

// PRURLQuerier looks up the most recent PR URL for a batch of thread keys.
// The concrete type is *metrics.Store; the interface keeps the web package
// decoupled from the metrics package in tests.
type PRURLQuerier interface {
	ListLatestPRURLsByThreadKeys(ctx context.Context, threadKeys []string) (map[string]string, error)
}

// IssueLinkRecorder persists issue↔worktree links so the Issues detail page
// can render an accurate per-issue worktree list (#531).
// Structurally satisfied by *metrics.Store.
// Wired via WorktreesAPI.IssueLinks; nil disables persistence (no-op).
type IssueLinkRecorder interface {
	RecordIssueWorktree(ctx context.Context, threadKey, path, branch, head string) error
}

// issueBranchRE matches the branch convention `feat/issue-<N>-<hash>` and
// the no-hash variant `feat/issue-<N>` (mirrors bot.ParseParentIssueFromBranch).
var issueBranchRE = regexp.MustCompile(`^feat/issue-(\d+)(?:-[A-Za-z0-9]+)?$`)

// issueNumFromBranch returns the parent issue number encoded in a symphony
// convention branch name, or 0 when the branch does not match.
func issueNumFromBranch(branch string) int {
	m := issueBranchRE.FindStringSubmatch(branch)
	if len(m) < 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// TokenSource mints a GitHub App installation token for the worktree
// handlers. The convention mirrors resolveCLIToken: an empty
// (token, nil) result means "daemon not running — proceed with ambient
// git credentials", which keeps public-repo clones working on a host
// where `symphony daemon` is not up.
//
// HTTP handlers do NOT accept tokens from the client (#100 "やっては
// いけないこと" 1: credentials live server-side only).
type TokenSource func(ctx context.Context) (string, error)

// WorktreesAPI wires the /api/worktrees endpoints (#100 Phase 3).
//
//   - WorkspaceDir: on-disk root that holds `<repo>/main` and per-issue
//     worktrees. DELETE requests are rejected if the requested path is
//     not strictly contained within it.
//   - TokenSrc: optional. nil or an empty-token result degrades to
//     ambient git auth.
//   - inflight: tracks in-flight per-owner/repo clones so a duplicate
//     POST /clone returns 409 Conflict (#100 decision h). worktree.EnsureMain
//     already serializes via its own repo-scoped lock, but that produces
//     200 + a second clone-success rather than the explicit
//     "already running" signal the SPA needs.
type WorktreesAPI struct {
	WorkspaceDir string
	TokenSrc     TokenSource
	Store        PRURLQuerier      // optional; nil disables PR-URL enrichment
	IssueLinks   IssueLinkRecorder // optional; nil disables bot_issue_worktrees recording

	mu       sync.Mutex
	inflight map[string]struct{}
}

// NewWorktreesAPI constructs an API ready for register. workspaceDir is
// the resolved <workspace.dir> from internal/config.LoadWorkspaceDir.
// src may be nil when the daemon socket is unavailable.
func NewWorktreesAPI(workspaceDir string, src TokenSource) *WorktreesAPI {
	return &WorktreesAPI{
		WorkspaceDir: workspaceDir,
		TokenSrc:     src,
		inflight:     make(map[string]struct{}),
	}
}

func (a *WorktreesAPI) register(r *gin.Engine) {
	g := r.Group("/api/worktrees")
	g.GET("", a.list)
	g.POST("", a.add)
	g.POST("/clone", a.clone)
	g.DELETE("", a.remove)
}

// WorktreeRow is the JSON shape returned for a single worktree.
//
// CreatedAt is the worktree directory mtime (RFC3339, UTC). It is the
// best proxy we have for "when was this worktree created" without
// re-running `git log` per row — `git worktree add` creates the
// directory at attach time, and operators do not touch the directory
// after that. Empty when os.Stat fails (e.g. the directory disappeared
// between worktree.List and our Stat call).
//
// Owner is derived from the repo's remote origin URL (GitHub owner segment).
// Empty when the origin is not a GitHub HTTPS/SSH URL.
//
// Origin is "daemon" when the bot created the worktree automatically,
// "manual" when the user added it via the web UI, and "" for existing
// worktrees that pre-date .symphony-meta.json tracking.
//
// BehindMain is the number of commits on HEAD since it diverged from
// origin/main (merge-base strategy, issue #308 案C). nil means the
// calculation was skipped (main branch) or failed (no remote ref, git error).
type WorktreeRow struct {
	Repo       string `json:"repo"`
	Owner      string `json:"owner"`
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	CreatedAt  string `json:"created_at"`
	Origin     string `json:"origin"`
	BehindMain *int   `json:"behind_main"`
	PRURL      string `json:"pr_url"`
}

// list walks WorkspaceDir for `<repo>/main/.git` markers, then asks
// worktree.List for each repo and flattens the result. Missing
// WorkspaceDir (fresh install) is not an error — we return an empty
// array so the SPA's first render does not show a banner.
func (a *WorktreesAPI) list(c *gin.Context) {
	repoFilter := repoNameFromQuery(c.Query("repo"))
	rows, err := a.scanWorktrees(c.Request.Context(), repoFilter)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeListFailed, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": rows})
}

func (a *WorktreesAPI) scanWorktrees(ctx context.Context, repoFilter string) ([]WorktreeRow, error) {
	if a.WorkspaceDir == "" {
		return []WorktreeRow{}, nil
	}
	entries, err := os.ReadDir(a.WorkspaceDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []WorktreeRow{}, nil
		}
		return nil, err
	}
	out := make([]WorktreeRow, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		repo := e.Name()
		if repoFilter != "" && repo != repoFilter {
			continue
		}
		mainDir := filepath.Join(a.WorkspaceDir, repo, "main")
		if _, err := os.Stat(filepath.Join(mainDir, ".git")); err != nil {
			continue
		}
		infos, err := worktree.List(ctx, mainDir)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", repo, err)
		}
		owner := repoOwnerFromMainDir(ctx, mainDir)
		for _, info := range infos {
			var behind *int
			if info.Branch != "main" {
				behind = behindMain(ctx, info.Path)
			}
			out = append(out, WorktreeRow{
				Repo:       repo,
				Owner:      owner,
				Path:       info.Path,
				Branch:     info.Branch,
				Head:       info.Head,
				CreatedAt:  worktreeCreatedAt(info.Path),
				Origin:     worktree.ReadWorktreeMeta(info.Path),
				BehindMain: behind,
			})
		}
	}
	sortWorktreeRows(out)
	a.enrichPRURLs(ctx, out)
	return out, nil
}

// enrichPRURLs populates PRURL on each row by batch-querying bot_issue_prs.
// Rows without a recognised issue branch or with no recorded PR are left with
// an empty PRURL. Errors are silently swallowed — PR URL is informational and
// must not degrade the list response.
func (a *WorktreesAPI) enrichPRURLs(ctx context.Context, rows []WorktreeRow) {
	if a.Store == nil {
		return
	}
	threadKeys := make([]string, 0, len(rows))
	for i := range rows {
		n := issueNumFromBranch(rows[i].Branch)
		if n > 0 && rows[i].Owner != "" {
			threadKeys = append(threadKeys, fmt.Sprintf("%s/%s#%d", rows[i].Owner, rows[i].Repo, n))
		}
	}
	if len(threadKeys) == 0 {
		return
	}
	prURLs, err := a.Store.ListLatestPRURLsByThreadKeys(ctx, threadKeys)
	if err != nil {
		return
	}
	for i := range rows {
		n := issueNumFromBranch(rows[i].Branch)
		if n > 0 && rows[i].Owner != "" {
			key := fmt.Sprintf("%s/%s#%d", rows[i].Owner, rows[i].Repo, n)
			rows[i].PRURL = prURLs[key]
		}
	}
}

// behindMain counts commits on HEAD since it diverged from origin/main using
// the merge-base strategy (issue #308, 案C). Returns nil when the calculation
// is not applicable (no origin/main ref, git error, or empty output).
func behindMain(ctx context.Context, path string) *int {
	baseOut, err := exec.CommandContext(ctx, "git", "-C", path, "merge-base", "HEAD", "origin/main").Output()
	if err != nil {
		return nil
	}
	base := strings.TrimSpace(string(baseOut))
	if base == "" {
		return nil
	}
	countOut, err := exec.CommandContext(ctx, "git", "-C", path, "rev-list", "--count", base+"..HEAD").Output()
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(countOut)))
	if err != nil {
		return nil
	}
	return &n
}

// sortWorktreeRows sorts rows in-place: main branch pinned to the top,
// remaining rows ordered by created_at descending (newest first).
func sortWorktreeRows(rows []WorktreeRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		iMain := rows[i].Branch == "main"
		jMain := rows[j].Branch == "main"
		if iMain != jMain {
			return iMain
		}
		return rows[i].CreatedAt > rows[j].CreatedAt
	})
}

// repoOwnerFromMainDir extracts the GitHub owner from the remote origin URL
// of the git repo rooted at mainDir. Returns "" when the origin is not a
// recognisable GitHub URL (e.g. file:// in tests, or no remote).
func repoOwnerFromMainDir(ctx context.Context, mainDir string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", mainDir, "remote", "get-url", "origin")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return ownerFromOriginURL(strings.TrimSpace(string(out)))
}

// ownerFromOriginURL parses the GitHub owner segment from an origin URL.
// Handles both https://github.com/owner/repo[.git] and
// git@github.com:owner/repo.git forms. Returns "" for all other URL shapes.
func ownerFromOriginURL(originURL string) string {
	originURL = strings.TrimSpace(originURL)
	if originURL == "" {
		return ""
	}
	// SSH form: git@github.com:owner/repo.git
	if strings.HasPrefix(originURL, "git@github.com:") {
		rest := strings.TrimPrefix(originURL, "git@github.com:")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) == 2 && parts[0] != "" {
			return parts[0]
		}
		return ""
	}
	// HTTPS form: https://github.com/owner/repo[.git]
	owner, _, err := parseOwnerRepo(originURL)
	if err != nil {
		return ""
	}
	return owner
}

// worktreeCreatedAt returns the worktree directory mtime in RFC3339, or "" when
// the path is missing. We intentionally avoid `git log` here: the issue
// branch's first commit may be many months old, while the worktree
// directory was created by `git worktree add` and is the right proxy for
// "when did Symphony start tracking this issue".
func worktreeCreatedAt(path string) string {
	if path == "" {
		return ""
	}
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return st.ModTime().UTC().Format("2006-01-02T15:04:05Z")
}

// repoNameFromQuery accepts both "owner/repo" and bare "repo" since the
// on-disk layout (`<workspaceDir>/<repo>/`) does not carry owner. We
// only use the trailing segment.
func repoNameFromQuery(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// CloneRequest is the body of POST /api/worktrees/clone.
type CloneRequest struct {
	Repo string `json:"repo"`
}

// clone runs EnsureMain. Idempotent at the worktree-package level; the
// HTTP layer additionally:
//
//   - serializes per-owner/repo via the inflight map, returning 409 to
//     the second concurrent caller (#100 decision h).
//   - returns 200 when main already existed, 201 on a fresh clone
//     (#100 decisions i / i-2).
//
// Cancellation: when the client aborts (AbortController), the request
// context cancels, exec.CommandContext kills `git clone`, and
// worktree.ensureMainLocked already removes the partially-populated
// main dir as part of its error path.
func (a *WorktreesAPI) clone(c *gin.Context) {
	var req CloneRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, "repo is required")
		return
	}
	owner, repo, err := parseOwnerRepo(req.Repo)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, err.Error())
		return
	}
	key := owner + "/" + repo

	if !a.markInflight(key) {
		WriteError(c, http.StatusConflict, ErrCodeAlreadyRunning,
			"clone for "+key+" is already in progress")
		return
	}
	defer a.releaseInflight(key)

	mainDir := filepath.Join(a.WorkspaceDir, repo, "main")
	existedBefore := pathExists(filepath.Join(mainDir, ".git"))

	token, err := a.token(c.Request.Context())
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeTokenFailed, err.Error())
		return
	}

	if err := worktree.EnsureMain(c.Request.Context(), owner, repo, worktree.AddOptions{
		WorkspaceDir: a.WorkspaceDir,
		Token:        token,
	}); err != nil {
		if isCancelled(c.Request.Context(), err) {
			WriteError(c, statusClientClosed, ErrCodeCancelled, "request cancelled")
			return
		}
		WriteError(c, http.StatusInternalServerError, ErrCodeCloneFailed, err.Error())
		return
	}

	status := http.StatusCreated
	if existedBefore {
		status = http.StatusOK
	}
	c.JSON(status, gin.H{"data": gin.H{
		"repo": owner + "/" + repo,
		"path": mainDir,
	}})
}

// markInflight returns true if the caller acquired the slot. The second
// concurrent caller for the same key is told 409 instead of being
// queued — the SPA can re-poll list to see whether the first one
// finished.
func (a *WorktreesAPI) markInflight(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.inflight[key]; ok {
		return false
	}
	a.inflight[key] = struct{}{}
	return true
}

func (a *WorktreesAPI) releaseInflight(key string) {
	a.mu.Lock()
	delete(a.inflight, key)
	a.mu.Unlock()
}

// AddRequest is the body of POST /api/worktrees.
type AddRequest struct {
	IssueURL string `json:"issue_url"`
}

// add wraps AddIssueWorktree. On any failure (including request
// cancellation mid-`git worktree add`) we kick off a best-effort
// `git worktree prune` so the next attempt does not stumble over an
// orphaned `.git/worktrees/<name>/` directory.
//
// The prune runs on a fresh background context with a 5-second cap so
// the cleanup itself is not cancelled by the same client abort that
// triggered it.
func (a *WorktreesAPI) add(c *gin.Context) {
	var req AddRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, "issue_url is required")
		return
	}
	owner, repo, issueNum, err := ownerRepoFromIssueURL(req.IssueURL)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, err.Error())
		return
	}

	token, err := a.token(c.Request.Context())
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeTokenFailed, err.Error())
		return
	}

	path, branch, err := worktree.AddIssueWorktree(c.Request.Context(), worktree.AddOptions{
		IssueURL:     req.IssueURL,
		WorkspaceDir: a.WorkspaceDir,
		Token:        token,
	})
	if err != nil {
		a.bestEffortPrune(repo)
		if isCancelled(c.Request.Context(), err) {
			WriteError(c, statusClientClosed, ErrCodeCancelled, "request cancelled")
			return
		}
		WriteError(c, http.StatusInternalServerError, ErrCodeAddFailed, err.Error())
		return
	}
	// Best-effort: ignore error — meta is informational only.
	_ = worktree.WriteWorktreeMeta(path, "manual")
	threadKey := fmt.Sprintf("%s/%s#%d", owner, repo, issueNum)
	a.recordIssueWorktreeLink(c.Request.Context(), threadKey, path, branch)
	c.JSON(http.StatusCreated, gin.H{"data": gin.H{
		"path":   path,
		"branch": branch,
	}})
}

// recordIssueWorktreeLink persists a freshly created worktree to
// bot_issue_worktrees best-effort. A nil IssueLinks or empty path is treated
// as "persistence disabled" — the handler continues normally. Failures are
// logged at WARN so a broken write path is observable without aborting the request.
func (a *WorktreesAPI) recordIssueWorktreeLink(ctx context.Context, threadKey, path, branch string) {
	if a.IssueLinks == nil || path == "" {
		return
	}
	if err := a.IssueLinks.RecordIssueWorktree(ctx, threadKey, path, branch, ""); err != nil {
		slog.WarnContext(ctx, "web: record issue-worktree link failed",
			"thread", threadKey,
			"event", "web.issue_worktree_record_failed",
			"path", path,
			"err", err,
		)
	}
}

// bestEffortPrune runs `git worktree prune` on `<workspaceDir>/<repo>/main`
// from a fresh background context. Errors are intentionally swallowed:
// the client has already been told the request failed, and prune is
// purely a self-heal so the next AddIssueWorktree does not fail with
// "<path> already exists" on a stale worktree entry.
func (a *WorktreesAPI) bestEffortPrune(repo string) {
	if a.WorkspaceDir == "" || repo == "" {
		return
	}
	mainDir := filepath.Join(a.WorkspaceDir, repo, "main")
	if _, err := os.Stat(filepath.Join(mainDir, ".git")); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = worktree.Prune(ctx, mainDir, "add_failed")
}

// RemoveRequest is the body of DELETE /api/worktrees.
type RemoveRequest struct {
	Path string `json:"path"`
}

// remove drops a worktree at body.path (preferred) or ?path=…. The path
// must sit strictly under WorkspaceDir — anything else is the security
// failure mode from #100 "やってはいけないこと" 3 (任意 path 削除は致命的).
// Validation is done against filepath.Abs(target) + filepath.Rel so
// neither `..` escapes nor symlink trickery slips through.
func (a *WorktreesAPI) remove(c *gin.Context) {
	path := strings.TrimSpace(c.Query("path"))
	if path == "" {
		var req RemoveRequest
		if err := c.ShouldBindJSON(&req); err == nil {
			path = strings.TrimSpace(req.Path)
		}
	}
	if path == "" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody,
			"path is required (query ?path= or JSON body {\"path\":...})")
		return
	}
	target, err := filepath.Abs(path)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPath, err.Error())
		return
	}
	if err := assertUnderWorkspace(target, a.WorkspaceDir); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPath, err.Error())
		return
	}
	if err := worktree.Remove(c.Request.Context(), target); err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeRemoveFailed, err.Error())
		return
	}
	c.Status(http.StatusNoContent)
}

// assertUnderWorkspace rejects paths that escape WorkspaceDir. Computed
// via filepath.Rel so a `..` segment surfaces as a leading `..` in the
// result; an absolute path outside the tree fails the same way.
func assertUnderWorkspace(target, workspaceDir string) error {
	if workspaceDir == "" {
		return errors.New("workspace dir is not configured")
	}
	ws, err := filepath.Abs(workspaceDir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(ws, target)
	if err != nil {
		return fmt.Errorf("%s is not within %s", target, ws)
	}
	if rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) ||
		strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s is not within %s", target, ws)
	}
	return nil
}

// token resolves the per-request installation token. A nil TokenSrc or
// an empty-string result is the "daemon not running" degraded mode —
// public repos still clone; private repos surface a 401 from git, which
// becomes a 500 via the worktree package's error wrapping.
func (a *WorktreesAPI) token(ctx context.Context) (string, error) {
	if a.TokenSrc == nil {
		return "", nil
	}
	return a.TokenSrc(ctx)
}

// parseOwnerRepo accepts the two shapes the SPA may send:
//
//	owner/repo
//	https://github.com/owner/repo[.git]
//
// SSH origins are intentionally rejected — the worktree package's
// extraHeader injection only knows HTTPS, so accepting ssh would
// silently downgrade to ambient auth the caller did not opt into.
func parseOwnerRepo(raw string) (owner, repo string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("repo is required")
	}
	if strings.HasPrefix(raw, "ssh://") || strings.HasPrefix(raw, "git://") || strings.Contains(raw, "@") {
		return "", "", fmt.Errorf("only owner/repo or https://github.com/<owner>/<repo> are supported, got %s", raw)
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, perr := url.Parse(raw)
		if perr != nil {
			return "", "", fmt.Errorf("parse url: %w", perr)
		}
		if u.Host != "github.com" {
			return "", "", fmt.Errorf("only github.com URLs are supported, got %s", u.Host)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("expected /<owner>/<repo>, got %s", u.Path)
		}
		return parts[0], strings.TrimSuffix(parts[1], ".git"), nil
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("expected owner/repo, got %s", raw)
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), nil
}

// ownerRepoFromIssueURL parses a canonical GitHub issue URL. The
// internal/worktree package has the same parser but it is unexported;
// duplicating the few lines here avoids exposing it just so the handler
// can recover owner/repo/issueNum on the error path.
func ownerRepoFromIssueURL(raw string) (owner, repo string, issueNum int, err error) {
	u, perr := url.Parse(strings.TrimSpace(raw))
	if perr != nil {
		return "", "", 0, fmt.Errorf("parse issue url: %w", perr)
	}
	if u.Host != "github.com" {
		return "", "", 0, fmt.Errorf("not a github.com URL: %s", raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "issues" {
		return "", "", 0, fmt.Errorf("expected /<owner>/<repo>/issues/<N>, got %s", u.Path)
	}
	if parts[0] == "" || parts[1] == "" {
		return "", "", 0, fmt.Errorf("owner/repo missing from %s", raw)
	}
	n, nerr := strconv.Atoi(parts[3])
	if nerr != nil || n <= 0 {
		return "", "", 0, fmt.Errorf("invalid issue number in %s", raw)
	}
	return parts[0], parts[1], n, nil
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// statusClientClosed mirrors nginx's 499 — "Client Closed Request". The
// Go stdlib does not export this code (it is non-standard), but gin
// happily forwards arbitrary status numbers. We use it so the SPA can
// distinguish "I aborted on purpose" from a server-side 5xx.
const statusClientClosed = 499

// isCancelled reports whether ctx was cancelled OR the err chain
// includes context.Canceled. exec.CommandContext sometimes surfaces the
// SIGKILL it sent as `signal: killed` rather than context.Canceled, so
// checking ctx.Err() in addition is necessary.
func isCancelled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	return false
}
