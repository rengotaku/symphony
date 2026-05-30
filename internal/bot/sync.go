package bot

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
	"symphony/internal/runner"
)

//go:embed sync_prompt.md
var syncPromptTemplate string

// BuildSyncPrompt constructs the Claude prompt for a sync proposal generation run.
// The prompt prepends the instruction template so Claude knows the required output
// format and rules before seeing the issue body and discussion comments.
func BuildSyncPrompt(issueBody string, humanComments []ghIssueComment) string {
	var sb strings.Builder
	sb.WriteString(syncPromptTemplate)
	sb.WriteString("\n\n---\n\n")
	sb.WriteString("# Issue 本文\n\n")
	sb.WriteString(issueBody)
	sb.WriteString("\n\n# 最近のコメント\n\n")
	for _, c := range humanComments {
		fmt.Fprintf(&sb, "## コメント %d (%s)\n\n%s\n\n", c.ID, c.CreatedAt.Format(time.RFC3339), c.Body)
	}
	return sb.String()
}

// SyncRunner handles the @symphony:opus /sync command — it generates a proposal
// from the current issue discussion and applies approved changes to the issue body.
type SyncRunner struct {
	cfg         *config.Config
	home        string
	logDir      string
	hc          *http.Client // classicToken for reads; installationToken for writes via tokenSource
	store       SyncStore
	poster      TasksCommentPoster
	tokenSource InstallationTokenSource

	newSessionID func() string
	runFn        func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)
	events       *EventRecorder
}

// NewSyncRunner creates a SyncRunner.
func NewSyncRunner(
	cfg *config.Config,
	home string,
	store SyncStore,
	poster TasksCommentPoster,
	tokenSource InstallationTokenSource,
) *SyncRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &SyncRunner{
		cfg:          cfg,
		home:         home,
		logDir:       filepath.Join(home, ".config", "symphony", "logs", "sync"),
		hc:           hc,
		store:        store,
		poster:       poster,
		tokenSource:  tokenSource,
		newSessionID: uuid.NewString,
	}
}

// WithRunFn overrides the underlying runner.RunBot call for tests.
func (r *SyncRunner) WithRunFn(fn func(ctx context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error)) *SyncRunner {
	r.runFn = fn
	return r
}

// WithEventRecorder attaches a bot_events recorder.
func (r *SyncRunner) WithEventRecorder(ev *EventRecorder) *SyncRunner {
	r.events = ev
	return r
}

// Handle processes a sync mention event. ev.SlashCmd is guaranteed to be
// "sync" by the dispatcher (#159); ev.SlashArgs carries the sub-command
// ("", "approve all", "approve 1,3", "reject all") which ParseMention has
// already split off from the body (#195).
func (r *SyncRunner) Handle(ctx context.Context, ev MentionEvent) error {
	rCopy := *r
	rCopy.poster = withReplyTo(r.poster, ev.HTMLURL)
	r = &rCopy
	if r.runFn == nil {
		r.runFn = runner.RunBot
	}

	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("sync: invalid NameWithOwner %q", ev.Thread.NameWithOwner)
	}

	approveNums, isRejectAll, isApproval, argsOK := ParseSyncSlashArgs(ev.SlashArgs)
	if isApproval {
		return r.applyApproval(ctx, ev, owner, repo, approveNums, isRejectAll)
	}

	// Empty args = bare /sync. Anything else that did not parse as an
	// approval is an unknown sub-command — surface the canonical hint.
	if !argsOK {
		prefix := invocationPrefixFor(ev, r.cfg.GetStringSlice("bot.mention_aliases"))
		msg := fmt.Sprintf("コメントが規定形式と一致しません。`%s /sync` で提案を生成、または `%s /sync approve all` / `%s /sync approve 1,3` / `%s /sync reject all` で操作してください。",
			prefix, prefix, prefix, prefix)
		return r.poster.Post(ctx, ev.Thread, msg)
	}

	return r.generateProposal(ctx, ev, owner, repo)
}

// ParseSyncSlashArgs parses the SlashArgs string of a `/sync` mention.
// Returns:
//   - argsOK=true, isApproval=false for "" (bare /sync → generate proposal)
//   - argsOK=true, isApproval=true, approveNums=nil for "approve all"
//   - argsOK=true, isApproval=true, approveNums=[1,3] for "approve 1,3"
//   - argsOK=true, isApproval=true, isRejectAll=true for "reject all"
//   - argsOK=false for any other (unknown sub-command / malformed numbers)
//
// SlashArgs has already been stripped of the alias / model / slash by
// ParseMention, so we operate on just the sub-command tokens here.
func ParseSyncSlashArgs(args string) (approveNums []int, isRejectAll, isApproval, argsOK bool) {
	if args == "" {
		return nil, false, false, true
	}
	if args == "approve all" {
		return nil, false, true, true
	}
	if args == "reject all" {
		return nil, true, true, true
	}
	if strings.HasPrefix(args, "approve ") {
		nums, err := parseAscendingInts(args[len("approve "):])
		if err != nil {
			return nil, false, false, false
		}
		return nums, false, true, true
	}
	return nil, false, false, false
}

// parseAscendingInts parses a comma-separated list of positive integers in
// strictly ascending order with no duplicates.
func parseAscendingInts(s string) ([]int, error) {
	parts := strings.Split(s, ",")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid number %q", p)
		}
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return nil, fmt.Errorf("empty list")
	}
	// Validate ascending, no duplicates.
	for i := 1; i < len(nums); i++ {
		if nums[i] <= nums[i-1] {
			return nil, fmt.Errorf("numbers must be strictly ascending")
		}
	}
	return nums, nil
}

// syncPointRe matches === SYNC POINT N: Section === ... === END === blocks.
var syncPointRe = regexp.MustCompile(`(?s)=== SYNC POINT (\d+): ([^\n]+) ===\n(.*?)\n=== END ===`)

// syncHTTPStatusRe extracts the HTTP status code from a PatchIssueBody error string.
var syncHTTPStatusRe = regexp.MustCompile(`HTTP (\d+)`)

// invocationPrefixFor builds the @alias[:model] string that mirrors the mention
// that triggered ev. The alias is matched against aliases (each may have a
// leading "@" which is stripped). The model suffix ":model" is appended only
// when ev.ModelAlias is non-empty. Falls back to aliases[0] (or "symphony")
// when ev.Body does not start with any known @alias.
func invocationPrefixFor(ev MentionEvent, aliases []string) string {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(ev.Body), "\n")
	firstLine = strings.TrimRight(strings.TrimSpace(firstLine), "\r")

	alias := ""
	for _, a := range aliases {
		a = strings.TrimPrefix(strings.TrimSpace(a), "@")
		if a == "" {
			continue
		}
		pfx := "@" + a
		if firstLine == pfx || strings.HasPrefix(firstLine, pfx+":") || strings.HasPrefix(firstLine, pfx+" ") {
			alias = a
			break
		}
	}
	if alias == "" {
		if len(aliases) > 0 {
			alias = strings.TrimPrefix(aliases[0], "@")
		} else {
			alias = "symphony"
		}
	}

	if ev.ModelAlias == "" {
		return "@" + alias
	}
	return "@" + alias + ":" + ev.ModelAlias
}

// syncPatchFailureMsg formats a PatchIssueBody error into a user-visible 1-line
// summary with a re-run hint, without including the raw HTTP response body.
// The re-run hint echoes the invocation alias/model from ev.
func syncPatchFailureMsg(ev MentionEvent, aliases []string, err error) string {
	prefix := invocationPrefixFor(ev, aliases)
	if m := syncHTTPStatusRe.FindStringSubmatch(err.Error()); len(m) >= 2 {
		return fmt.Sprintf(
			"⚠️ issue 本文の更新に失敗しました (PATCH HTTP %s)。\n提案は破棄されていないので、bug 修正後に再度 `%s /sync approve all` で再適用できます。",
			m[1],
			prefix,
		)
	}
	return fmt.Sprintf(
		"⚠️ issue 本文の更新に失敗しました。\n提案は破棄されていないので、bug 修正後に再度 `%s /sync approve all` で再適用できます。",
		prefix,
	)
}

// generateProposal fetches the issue body + recent comments, runs Claude, and
// posts the proposal comment.
func (r *SyncRunner) generateProposal(ctx context.Context, ev MentionEvent, owner, repo string) error {
	// Fetch issue body.
	issueBody, err := FetchIssueBody(ctx, r.hc, owner, repo, ev.Thread.Number)
	if err != nil {
		slog.WarnContext(ctx, "sync: issue fetch failed", "thread", ev.Thread.String(), "error", err)
		return r.poster.Post(ctx, ev.Thread, "⚠️ issue 本文の取得に失敗しました。しばらく待ってから再度お試しください。")
	}

	// Fetch recent comments since last sync-checkpoint (or all recent).
	var since time.Time
	if ts, ok := ParseSyncCheckpoint(issueBody); ok {
		since = ts
	}
	comments, err := FetchIssueCommentsSince(ctx, r.hc, owner, repo, ev.Thread.Number, since)
	if err != nil {
		slog.WarnContext(ctx, "sync: comments fetch failed", "thread", ev.Thread.String(), "error", err)
		comments = nil
	}

	// Filter bot comments.
	var humanComments []ghIssueComment
	for _, c := range comments {
		if c.User != nil && (c.User.Type == "Bot" || strings.HasSuffix(c.User.Login, "[bot]")) {
			continue
		}
		humanComments = append(humanComments, c)
	}

	// Early return when no human comments since checkpoint (decision 5).
	if len(humanComments) == 0 {
		return r.poster.Post(ctx, ev.Thread, "checkpoint 以降の議論コメントがありません。コメントが増えてから再度 sync を実行してください。")
	}

	// Check for existing pending proposal before overwriting (decision 3).
	_, prevCommentID, prevPoints, _ := r.store.GetSyncProposal(ctx, ev.Thread)
	hasPending := len(prevPoints) > 0

	// Build prompt with instruction template prepended.
	prompt := BuildSyncPrompt(issueBody, humanComments)

	// Run Claude.
	workDir := filepath.Join(r.home, ".config", "symphony", "sync", safeFilename(ev.Thread.String()))
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ sync: mkdir 失敗: %v", err))
	}
	projectsDir, err := EnsureClaudeProjectsDir(r.home, workDir)
	if err != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ sync: projects dir 失敗: %v", err))
	}

	if r.tokenSource == nil {
		return r.poster.Post(ctx, ev.Thread, "⚠️ sync: installation token source が未設定です。")
	}
	installToken, mintErr := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if mintErr != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ sync: installation token mint 失敗: %v", mintErr))
	}

	sessionID := r.newSessionID()
	logPath := filepath.Join(r.logDir, fmt.Sprintf("sync-%s-%d.log",
		safeFilename(ev.Thread.String()), time.Now().Unix()))
	_ = os.MkdirAll(r.logDir, 0o700)
	// #201: pre-create the per-run events.jsonl so log-event.sh has a target
	// other than $PWD/.symphony-events.jsonl inside the worktree.
	eventsLogPath, eventsErr := ensureEventsLogPath(logPath)
	if eventsErr != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ sync: events log の準備に失敗しました: %v", eventsErr))
	}

	const syncModelAlias = "opus"

	slog.InfoContext(ctx, "sync: running proposal generation", "thread", ev.Thread.String())

	res, runErr := r.runFn(ctx, runner.BotRunOptions{
		Cfg:               r.cfg,
		Home:              r.home,
		WorktreePath:      workDir,
		ClaudeProjectsDir: projectsDir,
		SessionID:         sessionID,
		Resume:            false,
		Prompt:            prompt,
		LogPath:           logPath,
		EventsLogPath:     eventsLogPath,
		Timeout:           DefaultBotTimeout,
		InstallationToken: installToken,
		ModelAlias:        syncModelAlias,
	})
	if runErr != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ sync 実行中にエラーが発生しました: %v", runErr))
	}

	if res.Reply == "" {
		return r.poster.Post(ctx, ev.Thread, "sync の実行結果が空でした。issue 本文とコメントを確認してください。")
	}

	// Check for NO SYNC NEEDED sentinel (decision 2).
	if strings.Contains(res.Reply, "=== NO SYNC NEEDED ===") {
		return r.poster.Post(ctx, ev.Thread, "議論内容は既に issue 本文に反映済みのため、sync 提案はありません。")
	}

	// Parse sync points from Claude output.
	points := parseSyncPoints(res.Reply)
	if len(points) == 0 {
		// Improved fallback with <details> fold for full Claude response (decision 4).
		msg := "Claude の出力から同期ポイントを検出できませんでした。\n\n<details><summary>Claude 応答全文</summary>\n\n" + res.Reply + "\n\n</details>"
		return r.poster.Post(ctx, ev.Thread, msg)
	}

	// Store proposal (overwrites any pending one — decision 3).
	proposalID := r.newSessionID()
	if storeErr := r.store.SetSyncProposal(ctx, ev.Thread, proposalID, 0, points); storeErr != nil {
		slog.WarnContext(ctx, "sync: store proposal failed", "thread", ev.Thread.String(), "error", storeErr)
	}

	// Format and post proposal comment.
	commentBody := formatSyncProposal(ev, points, r.cfg.GetStringSlice("bot.mention_aliases"))
	// Prepend overwrite notice when a pending proposal is being replaced (decision 3).
	if hasPending {
		var notice string
		if prevCommentID > 0 {
			notice = fmt.Sprintf("> ⚠️ 前回の提案（コメント #%d）は新しい提案で上書きされました。\n\n", prevCommentID)
		} else {
			notice = "> ⚠️ 前回の提案は新しい提案で上書きされました。\n\n"
		}
		commentBody = notice + commentBody
	}

	commentID, postErr := r.poster.PostGetID(ctx, ev.Thread, commentBody)
	if postErr != nil {
		return fmt.Errorf("post sync proposal: %w", postErr)
	}

	// Update stored comment_id.
	if storeErr := r.store.SetSyncProposal(ctx, ev.Thread, proposalID, commentID, points); storeErr != nil {
		slog.WarnContext(ctx, "sync: update proposal comment_id failed", "thread", ev.Thread.String(), "error", storeErr)
	}

	slog.InfoContext(ctx, "sync: proposal posted", "thread", ev.Thread.String(), "comment_id", commentID, "points", len(points))
	return nil
}

// parseSyncPoints extracts SyncPoint values from Claude's structured output.
func parseSyncPoints(output string) []SyncPoint {
	matches := syncPointRe.FindAllStringSubmatch(output, -1)
	var points []SyncPoint
	for _, m := range matches {
		num, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		section := strings.TrimSpace(m[2])
		content := strings.TrimSpace(m[3])
		// Extract content between --- delimiters if present.
		if idx := strings.Index(content, "\n---\n"); idx >= 0 {
			rest := content[idx+5:]
			if end := strings.Index(rest, "\n---"); end >= 0 {
				content = strings.TrimSpace(rest[:end])
			}
		}
		points = append(points, SyncPoint{
			Num:        num,
			Section:    section,
			NewContent: content,
		})
	}
	// Sort by Num to ensure stable ordering.
	sort.Slice(points, func(i, j int) bool { return points[i].Num < points[j].Num })
	return points
}

// formatSyncProposal formats the proposal comment body. The approval command
// prefix is derived from the invocation event so it echoes the alias and model
// alias the user actually typed rather than the config-default pair.
func formatSyncProposal(ev MentionEvent, points []SyncPoint, aliases []string) string {
	var sb strings.Builder
	sb.WriteString("## 📝 Sync 提案\n\n")
	sb.WriteString("以下のセクションを更新することを提案します:\n\n")
	for _, p := range points {
		fmt.Fprintf(&sb, "### SYNC POINT %d: %s\n\n", p.Num, p.Section)
		sb.WriteString("```\n")
		sb.WriteString(p.NewContent)
		sb.WriteString("\n```\n\n")
	}

	prefix := invocationPrefixFor(ev, aliases) + " /sync"

	sb.WriteString("---\n\n")
	sb.WriteString("承認するには以下のいずれかをコメントしてください:\n\n")
	fmt.Fprintf(&sb, "- 全承認: `%s approve all`\n", prefix)
	if len(points) > 0 {
		nums := make([]string, len(points))
		for i, p := range points {
			nums[i] = strconv.Itoa(p.Num)
		}
		fmt.Fprintf(&sb, "- 部分承認 (例): `%s approve %s`\n", prefix, strings.Join(nums[:min(2, len(nums))], ","))
	}
	fmt.Fprintf(&sb, "- 全却下: `%s reject all`\n", prefix)

	return sb.String()
}

// applyApproval applies approved sync points to the issue body.
func (r *SyncRunner) applyApproval(ctx context.Context, ev MentionEvent, owner, repo string, approveNums []int, isRejectAll bool) error {
	_, _, points, err := r.store.GetSyncProposal(ctx, ev.Thread)
	if err != nil {
		return fmt.Errorf("sync: get proposal: %w", err)
	}
	if len(points) == 0 {
		prefix := invocationPrefixFor(ev, r.cfg.GetStringSlice("bot.mention_aliases"))
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("保留中の sync 提案が見つかりません。先に `%s /sync` で提案を生成してください。", prefix))
	}

	// Handle reject all.
	if isRejectAll {
		if clearErr := r.store.ClearSyncProposal(ctx, ev.Thread); clearErr != nil {
			slog.WarnContext(ctx, "sync: clear proposal failed", "thread", ev.Thread.String(), "error", clearErr)
		}
		return r.poster.Post(ctx, ev.Thread, "提案を却下しました。")
	}

	// Filter to approved points.
	approved := points
	if approveNums != nil {
		approved = make([]SyncPoint, 0, len(approveNums))
		numSet := make(map[int]bool, len(approveNums))
		for _, n := range approveNums {
			numSet[n] = true
		}
		for _, p := range points {
			if numSet[p.Num] {
				approved = append(approved, p)
			}
		}
		if len(approved) == 0 {
			return r.poster.Post(ctx, ev.Thread, "指定された番号の提案ポイントが見つかりませんでした。")
		}
	}

	// Fetch current issue body.
	currentBody, fetchErr := FetchIssueBody(ctx, r.hc, owner, repo, ev.Thread.Number)
	if fetchErr != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ issue 本文の取得に失敗しました: %v", fetchErr))
	}

	// Apply each approved point.
	newBody := currentBody
	for _, p := range approved {
		newBody = replaceBodySection(newBody, p.Section, p.NewContent)
	}

	// Build installation-token HTTP client for writes.
	writeHC, writeErr := r.writeClient(ctx)
	if writeErr != nil {
		return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("⚠️ installation token mint 失敗: %v", writeErr))
	}

	// PATCH the issue body.
	if patchErr := PatchIssueBody(ctx, writeHC, owner, repo, ev.Thread.Number, newBody); patchErr != nil {
		return r.poster.Post(ctx, ev.Thread, syncPatchFailureMsg(ev, r.cfg.GetStringSlice("bot.mention_aliases"), patchErr))
	}

	// Upsert sync-checkpoint in the body.
	updatedBody := UpsertSyncCheckpoint(newBody, time.Now().UTC())
	_ = PatchIssueBody(ctx, writeHC, owner, repo, ev.Thread.Number, updatedBody)

	// Clear proposal from DB.
	if clearErr := r.store.ClearSyncProposal(ctx, ev.Thread); clearErr != nil {
		slog.WarnContext(ctx, "sync: clear proposal failed", "thread", ev.Thread.String(), "error", clearErr)
	}

	slog.InfoContext(ctx, "sync: proposal applied", "thread", ev.Thread.String(), "approved", len(approved))
	return r.poster.Post(ctx, ev.Thread, fmt.Sprintf("✅ %d 件の提案を issue 本文に適用しました。", len(approved)))
}

// writeClient builds an HTTP client with the installation token for write operations.
// It preserves the base transport from r.hc so test seams (redirect transports) still work.
func (r *SyncRunner) writeClient(ctx context.Context) (*http.Client, error) {
	if r.tokenSource == nil {
		return r.hc, nil
	}
	token, err := r.tokenSource.InstallationTokenWithMinTTL(ctx, 10*time.Minute)
	if err != nil {
		return nil, err
	}
	baseTransport := r.hc.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	return &http.Client{
		Transport: &classicTokenTransport{token: token, base: baseTransport},
	}, nil
}

// replaceBodySection replaces the content of ## sectionName in body.
// If no ## header is found, falls back to replacing a **sectionName:** value line.
// If neither is found, body is returned unchanged.
func replaceBodySection(body, sectionName, newContent string) string {
	header := "## " + sectionName
	idx := strings.Index(body, header)
	if idx < 0 {
		return replaceKeyValueLine(body, sectionName, newContent)
	}
	// Find the end of the section header line.
	afterHeader := idx + len(header)
	// Find the next newline after the header.
	nlIdx := strings.Index(body[afterHeader:], "\n")
	if nlIdx < 0 {
		// Section header is at end of body — replace entire tail.
		return body[:idx] + header + "\n" + newContent
	}
	sectionStart := afterHeader + nlIdx + 1 // start of section content

	// Find where section ends (next ## or end of body).
	sectionEnd := findSectionEnd(body, sectionStart)

	return body[:sectionStart] + newContent + "\n" + body[sectionEnd:]
}

// replaceKeyValueLine replaces a **key:** value line in body with newContent.
// If no matching line is found, body is returned unchanged.
func replaceKeyValueLine(body, key, newContent string) string {
	prefix := "**" + key + ":**"
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, prefix) {
			lines[i] = newContent
			return strings.Join(lines, "\n")
		}
	}
	return body
}
