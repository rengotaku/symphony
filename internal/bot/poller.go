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

// Poller watches Project v2 items whose Status is Backlog or In Review and
// surfaces them as bot Items. Comment polling, mention detection, and Claude
// dispatch are added in later sub-issues; this type is intentionally narrow.
type Poller struct {
	client ProjectClient
	cfg    *config.Config
}

// NewPoller wires a Poller. Callers control lifecycle: call Run to enter the
// polling loop, or Poll directly for one-shot use (e.g. tests, /once).
func NewPoller(client ProjectClient, cfg *config.Config) *Poller {
	return &Poller{client: client, cfg: cfg}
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
	}
	return nil
}

// Start launches the bot poller in a goroutine when cfg.BotEnabled is true.
// Returns (true, done) when started, where done is closed once Run exits;
// returns (false, nil) when the bot is disabled, leaving the existing
// Projects-driven flow untouched.
//
// Daemons should select on done to detect early bot termination so log
// signals are not lost.
func Start(ctx context.Context, client ProjectClient, cfg *config.Config) (started bool, done <-chan struct{}) {
	if !cfg.BotEnabled {
		return false, nil
	}
	p := NewPoller(client, cfg)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = p.Run(ctx)
	}()
	return true, exited
}
