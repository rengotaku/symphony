package symphony

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// ProjectClient abstracts GitHub Projects v2 operations for testability.
type ProjectClient interface {
	FetchItems(ctx context.Context, projectID string, filterOptionIDs ...string) ([]projects.Item, error)
	UpdateStatus(ctx context.Context, projectID, itemID, fieldID, optionID string) error
}

// Poller polls GitHub Projects v2 and dispatches ready items to the runner.
type Poller struct {
	client ProjectClient
	runner Runner
	state  *State
	cfg    *config.Config
	wg     sync.WaitGroup
}

func NewPoller(client ProjectClient, runner Runner, state *State, cfg *config.Config) *Poller {
	return &Poller{
		client: client,
		runner: runner,
		state:  state,
		cfg:    cfg,
	}
}

// Run starts the polling loop and blocks until ctx is cancelled.
// It waits for any in-flight runners to finish before returning.
func (p *Poller) Run(ctx context.Context) error {
	slog.InfoContext(ctx, "poller started", "interval", p.cfg.PollInterval, "project", p.cfg.ProjectID)
	ticker := time.NewTicker(p.cfg.PollInterval)
	defer ticker.Stop()

	// Poll immediately on startup.
	if err := p.poll(ctx); err != nil {
		slog.ErrorContext(ctx, "poll error", "error", err)
	}

	for {
		select {
		case <-ctx.Done():
			slog.InfoContext(ctx, "poller stopping, draining in-flight runners")
			p.wg.Wait()
			slog.InfoContext(ctx, "poller stopped")
			return nil
		case <-ticker.C:
			if err := p.poll(ctx); err != nil {
				slog.ErrorContext(ctx, "poll error", "error", err)
			}
		}
	}
}

// poll fetches Ready items and dispatches any not yet in-progress.
// Decision Log 20: max concurrent = 1.
func (p *Poller) poll(ctx context.Context) error {
	items, err := p.client.FetchItems(ctx, p.cfg.ProjectID, config.StatusReady)
	if err != nil {
		return fmt.Errorf("fetch ready items: %w", err)
	}

	for _, item := range items {
		if p.state.Len() >= 1 {
			slog.DebugContext(ctx, "max concurrency reached, skipping", "item", item.ID)
			break
		}
		if !p.state.TryAcquire(item) {
			continue
		}

		slog.InfoContext(ctx, "dispatching item", "id", item.ID, "title", item.Title, "url", item.URL)

		if err := p.client.UpdateStatus(ctx, p.cfg.ProjectID, item.ID, p.cfg.StatusFieldID, config.StatusInProgress); err != nil {
			p.state.Release(item.ID)
			slog.ErrorContext(ctx, "failed to update status to in-progress", "item", item.ID, "error", err)
			continue
		}

		p.wg.Add(1)
		go p.runItem(ctx, item)
	}
	return nil
}

// runItem executes the runner for one item, updating GitHub status on completion.
// A 30-second shutdown context ensures the final status write lands even after the
// main context is cancelled.
func (p *Poller) runItem(ctx context.Context, item projects.Item) {
	defer p.wg.Done()
	defer p.state.Release(item.ID)

	runErr := p.runner.Run(ctx, item)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if runErr != nil {
		slog.ErrorContext(ctx, "runner failed", "item", item.ID, "error", runErr)
		if updateErr := p.client.UpdateStatus(shutdownCtx, p.cfg.ProjectID, item.ID, p.cfg.StatusFieldID, config.StatusFailed); updateErr != nil {
			slog.ErrorContext(ctx, "failed to update status to failed", "item", item.ID, "error", updateErr)
		}
		return
	}

	if updateErr := p.client.UpdateStatus(shutdownCtx, p.cfg.ProjectID, item.ID, p.cfg.StatusFieldID, config.StatusInReview); updateErr != nil {
		slog.ErrorContext(ctx, "failed to update status to in-review", "item", item.ID, "error", updateErr)
	}
	slog.InfoContext(ctx, "item completed", "id", item.ID, "title", item.Title)
}

// Once fetches Ready items and optionally processes them. With dryRun=true it only lists.
func Once(ctx context.Context, client ProjectClient, cfg *config.Config, runner Runner, dryRun bool) ([]projects.Item, error) {
	items, err := client.FetchItems(ctx, cfg.ProjectID, config.StatusReady)
	if err != nil {
		return nil, fmt.Errorf("fetch ready items: %w", err)
	}

	if dryRun || len(items) == 0 {
		return items, nil
	}

	item := items[0]
	slog.InfoContext(ctx, "processing item", "id", item.ID, "title", item.Title, "url", item.URL)

	if err := client.UpdateStatus(ctx, cfg.ProjectID, item.ID, cfg.StatusFieldID, config.StatusInProgress); err != nil {
		return items, fmt.Errorf("update status: %w", err)
	}

	runErr := runner.Run(ctx, item)
	if runErr != nil {
		updateErr := client.UpdateStatus(ctx, cfg.ProjectID, item.ID, cfg.StatusFieldID, config.StatusFailed)
		return items, errors.Join(fmt.Errorf("runner: %w", runErr), updateErr)
	}

	if updateErr := client.UpdateStatus(ctx, cfg.ProjectID, item.ID, cfg.StatusFieldID, config.StatusInReview); updateErr != nil {
		return items, fmt.Errorf("update status to in-review: %w", updateErr)
	}
	return items, nil
}
