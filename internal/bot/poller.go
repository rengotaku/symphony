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

// Commenter is the subset of *CommentClient the poller depends on. Tests
// replace this with a fake to drive 200/304 paths without HTTP.
type Commenter interface {
	FetchSince(ctx context.Context, thread ThreadKey, since time.Time, etag string) (*FetchResult, error)
}

// ThreadCursorStore is the subset of *ThreadStore the poller depends on.
// Same rationale as Commenter: the loop is unit-testable in-process.
type ThreadCursorStore interface {
	Get(ctx context.Context, key ThreadKey) (ThreadState, bool, error)
	Upsert(ctx context.Context, st ThreadState) error
}

// MentionSink consumes detected mentions. The next sub-issue plugs Claude
// session dispatch here; this sub-issue only logs them. Returning an error
// is non-fatal: tick logs and moves on so one bad thread cannot stall the
// whole loop.
type MentionSink interface {
	Handle(ctx context.Context, ev MentionEvent) error
}

// LogSink is the default MentionSink used until Claude dispatch lands. It
// just emits a structured log line so operators can verify detection in dev.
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
// surfaces them as bot Items. It then polls each thread's comments with
// diff polling (since= + ETag) and dispatches detected mentions (matching
// any configured BotMentionAliases per #29's first-line-only rule) to the
// configured MentionSink. Claude session continuation is added in a later
// sub-issue.
type Poller struct {
	client   ProjectClient
	cfg      *config.Config
	threads  ThreadCursorStore
	comments Commenter
	sink     MentionSink
}

// NewPoller wires a Poller. Callers control lifecycle: call Run to enter the
// polling loop, or Poll directly for one-shot use (e.g. tests, /once).
//
// threads/comments/sink may be nil — when any of them is nil the poller
// degrades to "items only" mode and skips comment polling entirely. This
// keeps existing #17 callers compiling and lets daemon.go opt in once the
// bot's GitHub App http client is plumbed through.
func NewPoller(client ProjectClient, cfg *config.Config) *Poller {
	return &Poller{client: client, cfg: cfg, sink: LogSink{}}
}

// WithCommentPolling enables per-thread comment polling. All three
// dependencies must be non-nil. Returns the same poller for chaining.
func (p *Poller) WithCommentPolling(threads ThreadCursorStore, comments Commenter, sink MentionSink) *Poller {
	p.threads = threads
	p.comments = comments
	if sink != nil {
		p.sink = sink
	}
	return p
}

// Poll fetches the current Backlog and In Review items, then applies the
// #29 engagement-label opt-in filter when one is configured.
//
// Per parent #12 Decision Log #2 the bot scope is limited to those two
// statuses, so Poll passes both option IDs to the GraphQL layer rather than
// fetching everything and post-filtering. Items whose content has no
// repo/number coordinates (DraftIssue or unexpected schema rows) are
// dropped defensively. When BotEngagementLabel is set, items missing that
// label are also dropped — Project membership without the label means
// "in scope but bot opt-out", per #29.
func (p *Poller) Poll(ctx context.Context) ([]Item, error) {
	raw, err := p.client.FetchItems(ctx, p.cfg.ProjectID, config.StatusBacklog, config.StatusInReview)
	if err != nil {
		return nil, fmt.Errorf("fetch backlog/in-review items: %w", err)
	}

	required := p.cfg.BotEngagementLabel
	out := make([]Item, 0, len(raw))
	for _, it := range raw {
		if it.NameWithOwner == "" || it.Number == 0 {
			continue
		}
		if required != "" && !hasLabel(it.Labels, required) {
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
			Labels: append([]string(nil), it.Labels...),
		})
	}
	return out, nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// Run enters the polling loop and blocks until ctx is cancelled. It performs
// an immediate poll on entry so a freshly started daemon picks up work
// without waiting a full interval.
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
	for _, it := range items {
		slog.DebugContext(ctx, "bot item", "thread", it.Thread.String(), "status", it.StatusOptionID, "url", it.URL)
		if p.commentPollingEnabled() {
			p.pollThread(ctx, it)
		}
	}
	return nil
}

func (p *Poller) commentPollingEnabled() bool {
	return p.threads != nil && p.comments != nil && p.sink != nil
}

// pollThread runs one diff-poll for a single thread's comments. Errors are
// logged at warn level so a transient 5xx on one thread does not stop the
// loop. Per parent #12 the bot must be lossless about cursor advancement —
// a failed fetch leaves last_polled_at and last_etag untouched so the next
// tick re-attempts the same window.
//
// item carries the Project v2 metadata (issue title + status option id) so
// emitted MentionEvents can be enriched without the dispatch path needing
// a second round-trip to the issues endpoint.
func (p *Poller) pollThread(ctx context.Context, item Item) {
	thread := item.Thread
	st, _, err := p.threads.Get(ctx, thread)
	if err != nil {
		slog.WarnContext(ctx, "bot threads get failed", "thread", thread.String(), "error", err)
		return
	}

	since := st.LastPolledAt
	// First-poll seeding: avoid scanning unbounded history. The issue
	// explicitly forbids fetching every past comment (#18 やってはいけないこと).
	// Using time.Now() as the cursor means the next tick captures only
	// future comments, which is the desired Q&A semantics.
	firstPoll := since.IsZero()
	pollStartedAt := time.Now().UTC()
	if firstPoll {
		since = pollStartedAt
	}

	res, err := p.comments.FetchSince(ctx, thread, since, st.LastETag)
	if err != nil {
		slog.WarnContext(ctx, "bot comments fetch failed", "thread", thread.String(), "error", err)
		return
	}
	if res.PollInterval > 0 {
		slog.DebugContext(ctx, "bot poll interval hint", "thread", thread.String(), "x_poll_interval", res.PollInterval)
	}

	if res.NotModified {
		// 304 means nothing new; advance the polled-at cursor so subsequent
		// `since` queries shrink to the smallest possible diff window.
		st.LastPolledAt = pollStartedAt
		if res.NewETag != "" {
			st.LastETag = res.NewETag
		}
		if err := p.threads.Upsert(ctx, st); err != nil {
			slog.WarnContext(ctx, "bot threads upsert failed", "thread", thread.String(), "error", err)
		}
		return
	}

	events := ExtractMentions(thread, res.Comments, st.LastSeenCommentID, p.cfg.BotMentionAliases)
	for i := range events {
		events[i].IssueTitle = item.Title
		events[i].ItemStatusOptionID = item.StatusOptionID
		events[i].ProjectItemID = item.ProjectItemID
		if err := p.sink.Handle(ctx, events[i]); err != nil {
			slog.WarnContext(ctx, "bot mention sink failed", "thread", thread.String(), "comment_id", events[i].CommentID, "error", err)
		}
	}

	maxID := st.LastSeenCommentID
	for _, c := range res.Comments {
		if c.ID > maxID {
			maxID = c.ID
		}
	}
	st.LastSeenCommentID = maxID
	st.LastPolledAt = pollStartedAt
	if res.NewETag != "" {
		st.LastETag = res.NewETag
	}
	if err := p.threads.Upsert(ctx, st); err != nil {
		slog.WarnContext(ctx, "bot threads upsert failed", "thread", thread.String(), "error", err)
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

// StartWithComments is the comment-aware variant of Start. When threads,
// comments, and sink are all non-nil, the launched poller polls each
// Backlog/In Review thread's comments and forwards detected mentions to
// sink. When any of them is nil the poller falls back to items-only mode.
func StartWithComments(ctx context.Context, client ProjectClient, cfg *config.Config, threads ThreadCursorStore, comments Commenter, sink MentionSink) (started bool, done <-chan struct{}) {
	if !cfg.BotEnabled {
		return false, nil
	}
	p := NewPoller(client, cfg)
	if threads != nil && comments != nil {
		p.WithCommentPolling(threads, comments, sink)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = p.Run(ctx)
	}()
	return true, exited
}
