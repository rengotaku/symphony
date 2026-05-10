package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// ProjectClient is the subset of GitHub Projects v2 operations the bot poller
// needs. It is intentionally narrower than symphony.ProjectClient: the bot
// only reads, and may use a different auth (GitHub App installation token)
// than the existing Projects-driven flow.
type ProjectClient interface {
	FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]projects.Item, error)
}

// RepoCommenter is the subset of *CommentClient the poller depends on for
// the repo-stream poll path adopted in #31. Tests replace this with a fake
// to drive 200/304 paths without HTTP.
type RepoCommenter interface {
	FetchRepoStream(ctx context.Context, repo string, since time.Time, etag string) (*FetchResult, error)
}

// RepoCursorStore is the subset of *RepoStore the poller depends on. Same
// rationale as RepoCommenter: the loop is unit-testable in-process.
type RepoCursorStore interface {
	Get(ctx context.Context, repo string) (RepoCursor, bool, error)
	Upsert(ctx context.Context, c RepoCursor) error
}

// MentionSink consumes detected mentions. The dispatch pipeline added in
// #20 plugs Claude session dispatch here. Returning an error is non-fatal:
// tick logs and moves on so one bad thread cannot stall the whole loop.
type MentionSink interface {
	Handle(ctx context.Context, ev MentionEvent) error
}

// LogSink is the default MentionSink. It just emits a structured log line
// so operators can verify detection in dev.
type LogSink struct{}

// Handle logs the mention at info level and returns nil.
func (LogSink) Handle(ctx context.Context, ev MentionEvent) error {
	slog.InfoContext(ctx, "bot mention detected",
		"thread", ev.Thread.String(),
		"comment_id", ev.CommentID,
		"author", ev.AuthorLogin,
		"url", ev.HTMLURL,
	)
	return nil
}

// Poller watches Project v2 items whose Status is Backlog or In Review and
// surfaces them as bot Items. For comment polling (#31) it derives the
// distinct set of repositories from those items and polls each repo's
// /issues/comments stream once per tick — O(repos), not O(threads). Only
// comments that map back to an in-scope thread (Backlog/In Review) are
// dispatched as MentionEvents.
//
// Per parent #12 Decision Log (6) the bot's polling cost scales with the
// number of repositories the project spans, regardless of how many issues
// per repo are in scope. ETag conditional GETs keep steady-state requests
// off the rate limit budget entirely (304 = free).
type Poller struct {
	client   ProjectClient
	cfg      *config.Config
	repos    RepoCursorStore
	comments RepoCommenter
	sink     MentionSink
}

// NewPoller wires a Poller. Callers control lifecycle: call Run to enter
// the polling loop, or Poll directly for one-shot use (e.g. tests, /once).
//
// repos/comments/sink may be nil — when any of them is nil the poller
// degrades to "items only" mode and skips comment polling entirely. This
// keeps existing #17 callers compiling and lets daemon.go opt in once the
// bot's GitHub App http client is plumbed through.
func NewPoller(client ProjectClient, cfg *config.Config) *Poller {
	return &Poller{client: client, cfg: cfg, sink: LogSink{}}
}

// WithCommentPolling enables per-repo comment polling. All three
// dependencies must be non-nil. Returns the same poller for chaining.
func (p *Poller) WithCommentPolling(repos RepoCursorStore, comments RepoCommenter, sink MentionSink) *Poller {
	p.repos = repos
	p.comments = comments
	if sink != nil {
		p.sink = sink
	}
	return p
}

// Poll fetches the current Backlog and In Review items.
//
// Per parent #12 Decision Log #2 the bot scope is limited to those two
// statuses, so Poll passes both option IDs to the GraphQL layer rather than
// fetching everything and post-filtering. Items whose content has no
// repo/number coordinates (DraftIssue or unexpected schema rows) are
// dropped defensively.
func (p *Poller) Poll(ctx context.Context) ([]Item, error) {
	raw, err := p.client.FetchItems(ctx, p.cfg.ProjectID, config.StatusBacklog, config.StatusInReview)
	if err != nil {
		return nil, fmt.Errorf("fetch backlog/in-review items: %w", err)
	}

	out := make([]Item, 0, len(raw))
	for _, it := range raw {
		if it.NameWithOwner == "" || it.Number == 0 {
			continue
		}
		out = append(out, Item{
			ProjectItemID:  it.ID,
			URL:            it.URL,
			Title:          it.Title,
			StatusOptionID: it.StatusOptionID,
			Thread: ThreadKey{
				NameWithOwner: it.NameWithOwner,
				Number:        it.Number,
			},
		})
	}
	return out, nil
}

// Run enters the polling loop and blocks until ctx is cancelled. It
// performs an immediate poll on entry so a freshly started daemon picks up
// work without waiting a full interval.
func (p *Poller) Run(ctx context.Context) error {
	interval := p.cfg.BotPollInterval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	slog.InfoContext(ctx, "bot poller started", "interval", interval, "project", p.cfg.ProjectID)

	if err := p.tick(ctx); err != nil {
		slog.ErrorContext(ctx, "bot poll error", "error", err)
	}

	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			slog.InfoContext(ctx, "bot poller stopped")
			return nil
		case <-t.C:
			if err := p.tick(ctx); err != nil {
				slog.ErrorContext(ctx, "bot poll error", "error", err)
			}
		}
	}
}

func (p *Poller) tick(ctx context.Context) error {
	items, err := p.Poll(ctx)
	if err != nil {
		return err
	}
	slog.DebugContext(ctx, "bot poll fetched items", "count", len(items))
	if !p.commentPollingEnabled() {
		for _, it := range items {
			slog.DebugContext(ctx, "bot item", "thread", it.Thread.String(), "status", it.StatusOptionID, "url", it.URL)
		}
		return nil
	}

	scope, repos := buildScope(items)
	for _, repo := range repos {
		p.pollRepo(ctx, repo, scope)
	}
	return nil
}

func (p *Poller) commentPollingEnabled() bool {
	return p.repos != nil && p.comments != nil && p.sink != nil
}

// buildScope groups in-scope (Backlog / In Review) items by ThreadKey and
// returns both a thread→Item lookup and the distinct, deterministic list of
// repositories to poll. The deterministic order keeps log output and test
// expectations stable across runs.
func buildScope(items []Item) (map[ThreadKey]Item, []string) {
	scope := make(map[ThreadKey]Item, len(items))
	var repos []string
	seen := make(map[string]bool)
	for _, it := range items {
		if _, exists := scope[it.Thread]; !exists {
			scope[it.Thread] = it
		}
		if !seen[it.Thread.NameWithOwner] {
			seen[it.Thread.NameWithOwner] = true
			repos = append(repos, it.Thread.NameWithOwner)
		}
	}
	return scope, repos
}

// pollRepo runs one diff-poll of a single repository's /issues/comments
// stream and dispatches mentions for in-scope threads. Errors are logged
// at warn level so a transient 5xx on one repo does not stop the loop.
//
// Per parent #12 the bot must be lossless about cursor advancement: a
// failed fetch leaves the persisted last_polled_at / last_etag /
// last_seen_comment_id untouched so the next tick re-attempts the same
// window.
//
// scope carries the Project v2 metadata (issue title + status option id +
// project item id) for every in-scope ThreadKey so emitted MentionEvents
// can be enriched without the dispatch path needing a second round-trip
// to either the issues endpoint or the Project. Comments whose issue
// number does not appear in scope are dropped silently — they belong to
// issues outside Backlog/In Review.
func (p *Poller) pollRepo(ctx context.Context, repo string, scope map[ThreadKey]Item) {
	cursor, _, err := p.repos.Get(ctx, repo)
	if err != nil {
		slog.WarnContext(ctx, "bot repos get failed", "repo", repo, "error", err)
		return
	}

	since := cursor.LastPolledAt
	// First-poll seeding: avoid scanning unbounded history. Issue #31
	// inherits the same constraint as #18 — the bot must not fetch every
	// past comment in the repo. Using time.Now() as the cursor means the
	// next tick captures only future comments, the desired Q&A semantics.
	firstPoll := since.IsZero()
	pollStartedAt := time.Now().UTC()
	if firstPoll {
		since = pollStartedAt
	}

	res, err := p.comments.FetchRepoStream(ctx, repo, since, cursor.LastETag)
	if err != nil {
		slog.WarnContext(ctx, "bot repo-stream fetch failed", "repo", repo, "error", err)
		return
	}
	if res.PollInterval > 0 {
		slog.DebugContext(ctx, "bot poll interval hint", "repo", repo, "x_poll_interval", res.PollInterval)
	}

	if res.NotModified {
		// 304 means nothing new across this entire repo; advance
		// last_polled_at so the next `since` window shrinks to the
		// smallest possible diff.
		cursor.LastPolledAt = pollStartedAt
		if res.NewETag != "" {
			cursor.LastETag = res.NewETag
		}
		if err := p.repos.Upsert(ctx, cursor); err != nil {
			slog.WarnContext(ctx, "bot repos upsert failed", "repo", repo, "error", err)
		}
		return
	}

	// Compute the watermark over *every* comment returned, regardless of
	// whether it was in scope or matched a mention. The cursor is purely
	// a dedup guard; advancing it on out-of-scope comments is correct
	// because they cannot be re-dispatched even if the issue later moves
	// into Backlog/In Review (their ID is below the new watermark).
	maxID := cursor.LastSeenCommentID
	for _, c := range res.Comments {
		if c.ID > maxID {
			maxID = c.ID
		}
	}

	for _, c := range res.Comments {
		if c.ID <= cursor.LastSeenCommentID {
			continue
		}
		if c.IsBot() {
			continue
		}
		num, ok := c.IssueNumber()
		if !ok {
			continue
		}
		thread := ThreadKey{NameWithOwner: repo, Number: num}
		item, inScope := scope[thread]
		if !inScope {
			continue
		}
		if !ContainsMention(c.Body, p.cfg.BotMentionAliases) {
			continue
		}
		var login string
		if c.User != nil {
			login = c.User.Login
		}
		ev := MentionEvent{
			Thread:             thread,
			CommentID:          c.ID,
			AuthorLogin:        login,
			HTMLURL:            c.HTMLURL,
			Body:               c.Body,
			CreatedAt:          c.CreatedAt,
			IssueTitle:         item.Title,
			ItemStatusOptionID: item.StatusOptionID,
			ProjectItemID:      item.ProjectItemID,
		}
		if err := p.sink.Handle(ctx, ev); err != nil {
			slog.WarnContext(ctx, "bot mention sink failed", "thread", thread.String(), "comment_id", c.ID, "error", err)
		}
	}

	cursor.LastSeenCommentID = maxID
	cursor.LastPolledAt = pollStartedAt
	if res.NewETag != "" {
		cursor.LastETag = res.NewETag
	}
	if err := p.repos.Upsert(ctx, cursor); err != nil {
		slog.WarnContext(ctx, "bot repos upsert failed", "repo", repo, "error", err)
	}
}

// Start launches the bot poller in a goroutine when cfg.BotEnabled is true.
// Returns (true, done) when started, where done is closed once Run exits;
// returns (false, nil) when the bot is disabled, leaving the existing
// Projects-driven flow untouched.
//
// Daemons should select on done to detect early bot termination so log
// signals are not lost.
func Start(ctx context.Context, client ProjectClient, cfg *config.Config) (started bool, done <-chan struct{}) {
	return StartWithComments(ctx, client, cfg, nil, nil, nil)
}

// StartWithComments is the comment-aware variant of Start. When repos,
// comments, and sink are all non-nil, the launched poller polls each
// in-scope repository's /issues/comments stream and forwards detected
// mentions to sink. When any of them is nil the poller falls back to
// items-only mode.
func StartWithComments(ctx context.Context, client ProjectClient, cfg *config.Config, repos RepoCursorStore, comments RepoCommenter, sink MentionSink) (started bool, done <-chan struct{}) {
	if !cfg.BotEnabled {
		return false, nil
	}
	p := NewPoller(client, cfg)
	if repos != nil && comments != nil {
		p.WithCommentPolling(repos, comments, sink)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = p.Run(ctx)
	}()
	return true, exited
}
