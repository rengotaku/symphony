package runner

import (
	"context"
	_ "embed"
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

// ErrEmptyIssueBody is returned by WriteImplContext when the issue body is
// empty. Without a spec the impl runner has nothing to implement, so this
// fails fast with a Manual retry policy.
var ErrEmptyIssueBody = errors.New("issue body is empty")

// ErrSelfDeclareFailed is returned by WriteImplContext when the self-declared
// Tasks generation phase fails for any of the following reasons (#485):
//   - A-2: the model returned an empty response
//   - A-3: the model API returned an error (after retries)
//   - A-4: the response contained no task-checkbox items ("- [ ]")
//
// A-1 (empty issue body) is a distinct condition and surfaces as ErrEmptyIssueBody.
var ErrSelfDeclareFailed = errors.New("self-declared tasks generation failed")

// ErrContextFetch wraps a transient GitHub-API fetch failure (network error,
// timeout, 5xx, secondary rate limit). It is intentionally distinct from
// ErrSelfDeclareFailed: a network blip while fetching Q&A comments is an
// infrastructure error, not a self-declare content failure, so it must map to
// the auto-retriable "context_fetch" cause (PolicyClassAuto) rather than
// "self_declare_failed" (PolicyClassMention, which requires manual 🚀 re-apply)
// (#650).
var ErrContextFetch = errors.New("context fetch failed")

// SelfDeclareRunner runs an LLM call to generate the self-declared task list.
// The prompt already contains the issue spec (and optionally Q&A comments).
// modelAlias is "opus" or "sonnet" based on Q&A detection.
// Returns the plain-text task list, or an error when the API call fails.
type SelfDeclareRunner interface {
	Generate(ctx context.Context, prompt string, modelAlias string) (string, error)
}

//go:embed self_declare_tasks_prompt.md
var selfDeclareTasksPromptTemplate string

// taskItemRe matches a GFM task-list checkbox at the start of a line.
var taskItemRe = regexp.MustCompile(`(?m)^\s*- \[ \]`)

var issueRefRe = regexp.MustCompile(`#(\d+)`)

// Default limits — overridable via config.toml or SYMPHONY_RUNNER_CONTEXT_* env vars.
const (
	defaultCommentLimit        = 5
	defaultCommentBodyMaxChars = 1000
	defaultRelatedBodyMaxChars = 200
)

// GitHub-API fetch resilience knobs (#650). All GET requests share these.
const (
	// contextFetchHTTPTimeout caps a single HTTP request. Without it a hung
	// connection waits for the Linux TCP timeout (≒300s) before failing.
	// GitHub's normal response time is sub-second; 30s leaves ample margin.
	contextFetchHTTPTimeout = 30 * time.Second
	// defaultContextFetchMaxAttempts is the total GET attempts (1 try + retries)
	// for transient failures (network/timeout/5xx/429).
	defaultContextFetchMaxAttempts = 3
	// defaultContextFetchBaseBackoff is the first retry delay; it doubles each
	// attempt (exponential backoff).
	defaultContextFetchBaseBackoff = 500 * time.Millisecond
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
	client       *http.Client
	baseURL      string // overridable for tests; default "https://api.github.com"
	selfDeclarer SelfDeclareRunner
	// maxAttempts and baseBackoff override the retry defaults; zero values fall
	// back to defaultContextFetchMaxAttempts / defaultContextFetchBaseBackoff.
	// Tests set a tiny baseBackoff to keep retry paths fast.
	maxAttempts int
	baseBackoff time.Duration
}

func newContextFetcher(token string, sink projects.RateLimitSink) *contextFetcher {
	var transport http.RoundTripper = &bearerTransport{token: token, base: http.DefaultTransport}
	if sink != nil {
		transport = &projects.RateLimitCapturingTransport{Base: transport, Sink: sink}
	}
	return &contextFetcher{
		client:  &http.Client{Transport: transport, Timeout: contextFetchHTTPTimeout},
		baseURL: "https://api.github.com",
	}
}

// withSelfDeclarer returns a shallow copy of f with selfDeclarer set.
func (f *contextFetcher) withSelfDeclarer(sd SelfDeclareRunner) *contextFetcher {
	c := *f
	c.selfDeclarer = sd
	return &c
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
	return fetchAll[ghComment](ctx, f.getWithRetry, url)
}

// fetchHumanComments fetches all comments on the issue and returns those NOT
// posted by symphony-bot-* accounts (Decision Log #7 B-2 rule). Only the
// parent issue's own comments are considered; referenced sub-issues are not
// expanded.
func (f *contextFetcher) fetchHumanComments(ctx context.Context, owner, repo string, number int) ([]ghComment, error) {
	all, err := f.fetchComments(ctx, owner, repo, number)
	if err != nil {
		return nil, err
	}
	var human []ghComment
	for _, c := range all {
		if !isBotLogin(c.User.Login) {
			human = append(human, c)
		}
	}
	return human, nil
}

// isBotLogin reports whether login belongs to a symphony bot account.
// The B-2 rule excludes comments from accounts whose login starts with
// "symphony-bot-" (Decision Log #7).
func isBotLogin(login string) bool {
	return strings.HasPrefix(login, "symphony-bot-")
}

// hasTaskItems reports whether text contains at least one GFM task-list
// checkbox ("- [ ]"). Used for A-4 detection (#485 Decision Log #5).
func hasTaskItems(text string) bool {
	return taskItemRe.MatchString(text)
}

// buildSelfDeclarePrompt constructs the prompt for the self-declare run.
// When humanComments is non-empty (Q&A detected) they are appended to the
// prompt so the model can incorporate the discussion context (Decision Log #6).
func buildSelfDeclarePrompt(issueBody string, humanComments []ghComment) string {
	var b strings.Builder
	b.WriteString(selfDeclareTasksPromptTemplate)
	b.WriteString("\n\n## Issue 本文\n\n")
	b.WriteString(issueBody)
	if len(humanComments) > 0 {
		b.WriteString("\n\n## Q&A コメント\n\n")
		for _, c := range humanComments {
			fmt.Fprintf(&b, "**@%s** (%s)\n\n%s\n\n---\n\n", c.User.Login, c.CreatedAt, c.Body)
		}
	}
	return b.String()
}

// generateSelfDeclaredTasks runs the self-declare LLM phase and returns the
// plain-text task list to embed in context.md. Returns ErrSelfDeclareFailed
// (wrapping a cause) for conditions A-2, A-3, A-4.
func (f *contextFetcher) generateSelfDeclaredTasks(ctx context.Context, owner, repo string, issueNumber int, spec string) (string, error) {
	if f.selfDeclarer == nil {
		return "", fmt.Errorf("%w: no self-declare runner configured", ErrSelfDeclareFailed)
	}

	humanComments, err := f.fetchHumanComments(ctx, owner, repo, issueNumber)
	if err != nil {
		// #650: a network/timeout/5xx failure while fetching Q&A comments is an
		// infrastructure error, NOT a self-declare content failure. Surface it as
		// ErrContextFetch so the scheduler classifies it as auto-retriable
		// "context_fetch" instead of mention-only "self_declare_failed".
		return "", fmt.Errorf("%w: fetch Q&A comments: %v", ErrContextFetch, err)
	}

	// Decision Log #6: Q&A あり → opus、なし → sonnet
	modelAlias := "sonnet"
	if len(humanComments) > 0 {
		modelAlias = "opus"
	}

	prompt := buildSelfDeclarePrompt(spec, humanComments)

	result, runErr := f.selfDeclarer.Generate(ctx, prompt, modelAlias)
	if runErr != nil {
		// A-3: API error
		return "", fmt.Errorf("%w: claude API error: %v", ErrSelfDeclareFailed, runErr)
	}
	if strings.TrimSpace(result) == "" {
		// A-2: empty response
		return "", fmt.Errorf("%w: claude returned empty response", ErrSelfDeclareFailed)
	}
	if !hasTaskItems(result) {
		// A-4: no task checkboxes
		return "", fmt.Errorf("%w: generated response contains no task items", ErrSelfDeclareFailed)
	}
	return result, nil
}

func (f *contextFetcher) fetchItem(ctx context.Context, owner, repo string, number int) (*ghItem, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/issues/%d", f.baseURL, owner, repo, number)
	body, _, err := f.getWithRetry(ctx, url)
	if err != nil {
		return nil, err
	}
	var item ghItem
	if err := json.Unmarshal(body, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// httpGetter performs an authenticated GET and returns the response body and
// headers. It encapsulates the retry policy so fetchAll stays storage-agnostic.
type httpGetter func(ctx context.Context, url string) ([]byte, http.Header, error)

// fetchAll retrieves all pages from a GitHub paginated endpoint, following the
// Link rel="next" header. get applies the shared HTTP retry policy.
func fetchAll[T any](ctx context.Context, get httpGetter, url string) ([]T, error) {
	var all []T
	next := url
	for next != "" {
		body, header, err := get(ctx, next)
		if err != nil {
			return nil, err
		}
		var page []T
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)
		next = parseLinkNext(header.Get("Link"))
	}
	return all, nil
}

// getWithRetry issues an authenticated GET, retrying transient failures
// (network errors, request timeouts, 5xx, 429) up to maxAttempts with
// exponential backoff. A 429 Retry-After header, when larger than the computed
// backoff, is honored. Non-transient HTTP statuses (4xx other than 429) and a
// canceled context fail immediately without retry (#650).
func (f *contextFetcher) getWithRetry(ctx context.Context, url string) ([]byte, http.Header, error) {
	var lastErr error
	attempts := f.attempts()
	for attempt := 1; attempt <= attempts; attempt++ {
		body, header, retryable, err := f.getOnce(ctx, url)
		if err == nil {
			return body, header, nil
		}
		lastErr = err
		if !retryable || attempt == attempts {
			break
		}
		if waitErr := sleepCtx(ctx, f.backoffDuration(attempt, header)); waitErr != nil {
			return nil, nil, waitErr
		}
	}
	return nil, nil, lastErr
}

// getOnce performs a single GET. retryable reports whether a failed attempt is
// worth retrying.
func (f *contextFetcher) getOnce(ctx context.Context, url string) (body []byte, header http.Header, retryable bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, nil, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := f.client.Do(req)
	if err != nil {
		// Network error or client (Timeout) deadline. Retry unless the parent
		// context itself was canceled/expired — that is not transient.
		return nil, nil, ctx.Err() == nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, isTransientStatus(resp.StatusCode), fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if readErr != nil {
		return nil, resp.Header, true, readErr
	}
	return body, resp.Header, false, nil
}

// attempts returns the configured GET attempt count, falling back to the default.
func (f *contextFetcher) attempts() int {
	if f.maxAttempts > 0 {
		return f.maxAttempts
	}
	return defaultContextFetchMaxAttempts
}

// backoffDuration computes the delay before the next retry: exponential from
// baseBackoff, raised to a 429 Retry-After value when that is larger.
func (f *contextFetcher) backoffDuration(attempt int, header http.Header) time.Duration {
	base := f.baseBackoff
	if base <= 0 {
		base = defaultContextFetchBaseBackoff
	}
	d := base << (attempt - 1)
	if header != nil {
		if ra := parseRetryAfterSeconds(header.Get("Retry-After")); ra > d {
			d = ra
		}
	}
	return d
}

// isTransientStatus reports whether an HTTP status warrants a retry: 429 (rate
// limit) or any 5xx.
func isTransientStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= 500
}

// parseRetryAfterSeconds parses the delta-seconds form of a Retry-After header.
// Returns 0 when absent or not a valid non-negative integer (the HTTP-date form
// is not used by the GitHub API).
func parseRetryAfterSeconds(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// sleepCtx waits for d or until ctx is done, whichever comes first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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

// WriteImplContext writes a context file for the impl phase using the issue
// body directly as the implementation spec. The file intentionally omits past
// discussion comments so the impl runner starts with a clean context.
//
// The 🚀 reaction is the single gate (BacklogRocketRunner flips Backlog → Ready);
// no marker in the body is required. The self-declare Tasks phase (#485) runs
// before impl starts.
func (f *contextFetcher) WriteImplContext(ctx context.Context, owner, repo string, issueNumber int, issueBody string, _ config.RunnerConfig) (string, error) {
	spec := strings.TrimSpace(issueBody)
	if spec == "" {
		return "", fmt.Errorf("%w; add the spec to the issue body and re-apply 🚀 reaction", ErrEmptyIssueBody)
	}
	// Self-declare Tasks phase (#485): generate task list before impl starts.
	selfDeclaredTasks, sdErr := f.generateSelfDeclaredTasks(ctx, owner, repo, issueNumber, spec)
	if sdErr != nil {
		return "", sdErr
	}
	content := buildImplContextMarkdownFromBody(spec, selfDeclaredTasks)

	repoSlug := strings.ReplaceAll(fmt.Sprintf("%s-%s", owner, repo), "/", "-")
	path := fmt.Sprintf("%s/symphony-impl-context-%s-%d-%d.md",
		os.TempDir(), repoSlug, issueNumber, time.Now().Unix())
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write impl context file: %w", err)
	}
	return path, nil
}

// buildImplContextMarkdownFromBody assembles the markdown for impl-phase context.
// selfDeclaredTasks is the output of the self-declare LLM phase (#485);
// when non-empty it is embedded as a "## Self-declared Tasks" section.
func buildImplContextMarkdownFromBody(issueBody, selfDeclaredTasks string) string {
	var sb strings.Builder
	sb.WriteString("# Issue Context (Impl Phase)\n\n")
	fmt.Fprintf(&sb, "_Symphony が %s に生成_\n\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	sb.WriteString("## Issue Body\n\n")
	sb.WriteString(issueBody)
	sb.WriteString("\n")
	if selfDeclaredTasks != "" {
		sb.WriteString("\n## Self-declared Tasks\n\n")
		sb.WriteString(selfDeclaredTasks)
		sb.WriteString("\n")
	}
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
