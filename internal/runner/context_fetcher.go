package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// ErrNoTasksLinkMarker is returned by WriteImplContext when the issue body
// lacks both a `<!-- symphony:tasks-link comment_id=... -->` marker and a
// `<!-- symphony:skip-tasks -->` marker. Distinguished from generic
// context_fetch failures because it is a permanent condition until the
// operator runs `@symphony:opus tasks` or adds a 🚀 reaction, so retrying
// is futile.
var ErrNoTasksLinkMarker = errors.New("no tasks-link marker found in issue body")

// ErrEmptyIssueBody is returned by WriteImplContext when the skip-tasks marker
// is present but the issue body has no actual content beyond the marker.
// Without a spec the impl runner has nothing to implement, so this fails fast
// with a Manual retry policy (#206).
var ErrEmptyIssueBody = errors.New("issue body is empty under skip-tasks marker")

var issueRefRe = regexp.MustCompile(`#(\d+)`)

// implTasksLinkRe matches <!-- symphony:tasks-link comment_id=<N> ... -->.
// Mirrors bot.ParseTasksLinkMarker without importing the bot package (import cycle).
var implTasksLinkRe = regexp.MustCompile(`<!-- symphony:tasks-link comment_id=(\d+)[^>]* -->`)

// implSkipTasksRe matches the skip-tasks marker (#206). Kept here, parallel
// to implTasksLinkRe, to avoid importing the bot package (would create an
// import cycle: bot already imports runner).
var implSkipTasksRe = regexp.MustCompile(`<!-- symphony:skip-tasks -->`)

// Default limits — overridable via config.toml or SYMPHONY_RUNNER_CONTEXT_* env vars.
const (
	defaultCommentLimit        = 5
	defaultCommentBodyMaxChars = 1000
	defaultRelatedBodyMaxChars = 200
)

type ghComment struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// ghItem represents a GitHub issue or PR from the REST API.
// PullRequest is non-nil when the item is a pull request.
type ghItem struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest *struct{} `json:"pull_request,omitempty"`
}

type contextFetcher struct {
	client  *http.Client
	baseURL string // overridable for tests; default "https://api.github.com"
}

func newContextFetcher(token string, sink projects.RateLimitSink) *contextFetcher {
	var transport http.RoundTripper = &bearerTransport{token: token, base: http.DefaultTransport}
	if sink != nil {
		transport = &projects.RateLimitCapturingTransport{Base: transport, Sink: sink}
	}
	return &contextFetcher{
		client:  &http.Client{Transport: transport},
		baseURL: "https://api.github.com",
	}
}

// WriteContext fetches issue comments and referenced issues/PRs, writes them to
// a temp file, and returns the file path. On error the empty string is returned.
// Limits (comment count, body length) are taken from runnerCfg; zero values fall
// back to the package-level defaults.
func (f *contextFetcher) WriteContext(ctx context.Context, owner, repo string, issueNumber int, issueBody string, runnerCfg config.RunnerConfig) (string, error) {
	limit := runnerCfg.ContextCommentLimit
	if limit <= 0 {
		limit = defaultCommentLimit
	}
	commentMaxChars := runnerCfg.ContextCommentBodyMaxChars
	if commentMaxChars <= 0 {
		commentMaxChars = defaultCommentBodyMaxChars
	}
	relatedMaxChars := runnerCfg.ContextRelatedBodyMaxChars
	if relatedMaxChars <= 0 {
		relatedMaxChars = defaultRelatedBodyMaxChars
	}

	allComments, err := f.fetchComments(ctx, owner, repo, issueNumber)
	if err != nil {
		return "", fmt.Errorf("fetch comments: %w", err)
	}
	// Remove Symphony auto-comments first, then cap to limit.
	// totalRealComments is compared against len(comments) so the "latest N / total M" note
	// only fires when real comments were actually dropped by the cap (not auto-comment filtering).
	realComments := removeSymphonyAutoComments(allComments)
	totalRealComments := len(realComments)
	comments := capComments(realComments, limit)

	// Collect all #N refs from body and comments, deduplicated.
	refs := extractRefs(issueBody)
	for _, c := range allComments {
		for ref := range extractRefs(c.Body) {
			refs[ref] = struct{}{}
		}
	}
	delete(refs, issueNumber) // exclude self

	// Fetch each referenced item (best-effort; skip on error).
	var relatedIssues, relatedPRs []ghItem
	for num := range refs {
		item, fetchErr := f.fetchItem(ctx, owner, repo, num)
		if fetchErr != nil {
			continue
		}
		if item.PullRequest != nil {
			relatedPRs = append(relatedPRs, *item)
		} else {
			relatedIssues = append(relatedIssues, *item)
		}
	}
	sort.Slice(relatedIssues, func(i, j int) bool { return relatedIssues[i].Number < relatedIssues[j].Number })
	sort.Slice(relatedPRs, func(i, j int) bool { return relatedPRs[i].Number < relatedPRs[j].Number })

	content := buildContextMarkdown(comments, totalRealComments, relatedIssues, relatedPRs, commentMaxChars, relatedMaxChars)

	repoSlug := strings.ReplaceAll(fmt.Sprintf("%s-%s", owner, repo), "/", "-")
	path := fmt.Sprintf("%s/symphony-context-%s-%d-%d.md",
		os.TempDir(), repoSlug, issueNumber, time.Now().Unix())
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write context file: %w", err)
	}
	return path, nil
}

func (f *contextFetcher) fetchComments(ctx context.Context, owner, repo string, number int) ([]ghComment, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments?per_page=100", f.baseURL, owner, repo, number)
	return fetchAll[ghComment](ctx, f.client, url)
}

func (f *contextFetcher) fetchItem(ctx context.Context, owner, repo string, number int) (*ghItem, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/issues/%d", f.baseURL, owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var item ghItem
	if err := json.NewDecoder(resp.Body).Decode(&item); err != nil {
		return nil, err
	}
	return &item, nil
}

// fetchAll retrieves all pages from a GitHub paginated endpoint.
func fetchAll[T any](ctx context.Context, client *http.Client, url string) ([]T, error) {
	var all []T
	next := url
	for next != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, http.NoBody)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		var page []T
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)
		next = parseLinkNext(resp.Header.Get("Link"))
	}
	return all, nil
}

// parseLinkNext extracts the next-page URL from a GitHub Link header.
// Returns "" when there is no next page.
func parseLinkNext(link string) string {
	for _, part := range strings.Split(link, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		if start := strings.Index(part, "<"); start != -1 {
			if end := strings.Index(part[start:], ">"); end > 0 {
				return part[start+1 : start+end]
			}
		}
	}
	return ""
}

// extractRefs finds all #N references in text and returns them as a number set.
func extractRefs(text string) map[int]struct{} {
	refs := map[int]struct{}{}
	for _, m := range issueRefRe.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			refs[n] = struct{}{}
		}
	}
	return refs
}

// buildContextMarkdown assembles the markdown content for the context file.
// totalRealComments is the count before the cap; when it exceeds len(comments) a note is shown.
// commentMaxChars and relatedMaxChars are the per-body truncation limits.
func buildContextMarkdown(comments []ghComment, totalRealComments int, issues, prs []ghItem, commentMaxChars, relatedMaxChars int) string {
	var sb strings.Builder
	sb.WriteString("# Issue Context\n\n")
	fmt.Fprintf(&sb, "_Symphony が %s に生成_\n\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))

	if len(comments) > 0 {
		if totalRealComments > len(comments) {
			fmt.Fprintf(&sb, "## Issue コメント（最新 %d 件 / 全 %d 件、Symphony 自動コメントを除く）\n\n",
				len(comments), totalRealComments)
		} else {
			sb.WriteString("## Issue コメント\n\n")
		}
		for _, c := range comments {
			fmt.Fprintf(&sb, "**@%s** (%s)\n\n%s\n\n---\n\n",
				c.User.Login, c.CreatedAt, truncateBody(c.Body, commentMaxChars))
		}
	}

	if len(issues) > 0 {
		sb.WriteString("## 関連 Issue\n\n")
		for _, iss := range issues {
			fmt.Fprintf(&sb, "### #%d %s (%s)\n\n**URL**: %s\n\n%s\n\n---\n\n",
				iss.Number, iss.Title, iss.State, iss.HTMLURL, truncateBody(iss.Body, relatedMaxChars))
		}
	}

	if len(prs) > 0 {
		sb.WriteString("## 関連 Pull Request\n\n")
		for _, pr := range prs {
			fmt.Fprintf(&sb, "### PR #%d %s (%s)\n\n**URL**: %s\n\n%s\n\n---\n\n",
				pr.Number, pr.Title, pr.State, pr.HTMLURL, truncateBody(pr.Body, relatedMaxChars))
		}
	}

	return sb.String()
}

// isSymphonyAutoComment reports whether a comment was auto-posted by Symphony.
func isSymphonyAutoComment(body string) bool {
	return strings.HasPrefix(body, "## Symphony ")
}

// removeSymphonyAutoComments returns a new slice with Symphony auto-comments removed.
func removeSymphonyAutoComments(comments []ghComment) []ghComment {
	filtered := make([]ghComment, 0, len(comments))
	for _, c := range comments {
		if !isSymphonyAutoComment(c.Body) {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

// capComments returns the most recent n comments; returns all if len <= n.
func capComments(comments []ghComment, n int) []ghComment {
	if len(comments) > n {
		return comments[len(comments)-n:]
	}
	return comments
}

// parseImplTasksLinkMarker extracts comment_id from a
// <!-- symphony:tasks-link comment_id=NNN ... --> marker in body.
// Returns (0, false) when no such marker exists.
func parseImplTasksLinkMarker(body string) (commentID int64, ok bool) {
	m := implTasksLinkRe.FindStringSubmatch(body)
	if m == nil {
		return 0, false
	}
	var id int64
	if _, err := fmt.Sscanf(m[1], "%d", &id); err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// fetchComment fetches a single issue comment by its numeric ID.
func (f *contextFetcher) fetchComment(ctx context.Context, owner, repo string, commentID int64) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/issues/comments/%d", f.baseURL, owner, repo, commentID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var c ghComment
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return "", err
	}
	return c.Body, nil
}

// WriteImplContext writes a context file for the impl phase containing only
// the Tasks comment referenced by the tasks-link marker in issueBody. The
// file intentionally omits past discussion comments so the impl runner starts
// with a clean context derived from issue body + Tasks SoT (#175).
//
// Precedence (#206):
//  1. tasks-link marker present → fetch and embed that comment (existing path)
//  2. skip-tasks marker present and body has content beyond the marker →
//     embed the issue body itself as the spec (Phase 2 fast-path)
//  3. neither marker → ErrNoTasksLinkMarker
//
// When both markers coexist, tasks-link wins because the explicit Tasks comment
// reflects the curated breakdown decided through the discussion flow.
func (f *contextFetcher) WriteImplContext(ctx context.Context, owner, repo string, issueNumber int, issueBody string, _ config.RunnerConfig) (string, error) {
	var content string
	if commentID, ok := parseImplTasksLinkMarker(issueBody); ok {
		tasksBody, err := f.fetchComment(ctx, owner, repo, commentID)
		if err != nil {
			return "", fmt.Errorf("fetch tasks comment %d: %w", commentID, err)
		}
		content = buildImplContextMarkdown(tasksBody)
	} else if implSkipTasksRe.MatchString(issueBody) {
		spec := stripImplSkipTasksMarker(issueBody)
		if strings.TrimSpace(spec) == "" {
			return "", fmt.Errorf("%w; add the spec to the issue body and re-react", ErrEmptyIssueBody)
		}
		content = buildImplContextMarkdownFromBody(spec)
	} else {
		return "", fmt.Errorf("%w; run `@symphony:opus tasks` first or add a 🚀 reaction (#206)", ErrNoTasksLinkMarker)
	}

	repoSlug := strings.ReplaceAll(fmt.Sprintf("%s-%s", owner, repo), "/", "-")
	path := fmt.Sprintf("%s/symphony-impl-context-%s-%d-%d.md",
		os.TempDir(), repoSlug, issueNumber, time.Now().Unix())
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write impl context file: %w", err)
	}
	return path, nil
}

// stripImplSkipTasksMarker removes the skip-tasks marker line from body so the
// rendered context file does not include the meta marker in the user-visible
// spec section.
func stripImplSkipTasksMarker(body string) string {
	return strings.TrimSpace(implSkipTasksRe.ReplaceAllString(body, ""))
}

// buildImplContextMarkdownFromBody assembles the markdown for impl-phase
// context when the spec comes from the issue body itself (#206 Phase 2).
func buildImplContextMarkdownFromBody(issueBody string) string {
	var sb strings.Builder
	sb.WriteString("# Issue Context (Impl Phase, skip-tasks)\n\n")
	fmt.Fprintf(&sb, "_Symphony が %s に生成_\n\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	sb.WriteString("## Issue Body\n\n")
	sb.WriteString(issueBody)
	sb.WriteString("\n")
	return sb.String()
}

// buildImplContextMarkdown assembles the markdown for impl-phase context.
// Only includes the Tasks comment; discussion history is intentionally omitted.
func buildImplContextMarkdown(tasksCommentBody string) string {
	var sb strings.Builder
	sb.WriteString("# Issue Context (Impl Phase)\n\n")
	fmt.Fprintf(&sb, "_Symphony が %s に生成_\n\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	sb.WriteString("## Tasks\n\n")
	sb.WriteString(tasksCommentBody)
	sb.WriteString("\n")
	return sb.String()
}

// filterComments removes Symphony auto-comments and returns the most recent n.
// Kept for backward compatibility with tests.
func filterComments(comments []ghComment, n int) []ghComment {
	return capComments(removeSymphonyAutoComments(comments), n)
}

// truncateBody truncates s to at most maxChars Unicode code points, appending "…" when truncated.
// Counts by rune to avoid splitting multi-byte characters (e.g. Japanese, emoji).
func truncateBody(s string, maxChars int) string {
	if utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	return string([]rune(s)[:maxChars]) + "…"
}
