package bot

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"symphony/internal/config"
	"symphony/internal/contextdoc"
)

// ContextDocSweeper generates context docs for project items that do not have
// them yet. It is triggered at bot startup (runSplit) so parent issues that
// have not yet had context docs generated — items stuck in Backlog when the
// bot was stopped, issues added via the command-board, etc. — eventually
// get docs without waiting for an explicit `/clarify` invocation (#328).
//
// The sweeper is idempotent: it calls SyncFromGitHub with force=false, which
// is a no-op when _index.md already exists for the resolved top-level parent.
// An in-process cache (confirmed) prevents redundant API calls across ticks
// for items whose docs are already confirmed present.
type ContextDocSweeper struct {
	hc   *http.Client // authenticated with GitHub classic PAT
	home string

	confirmedMu sync.Mutex
	confirmed   map[string]bool // "owner/repo#N" → docs confirmed present
}

// NewContextDocSweeper builds a sweeper that uses cfg.GetString("gh_classic_token") for
// GitHub REST reads. home is the user home directory (e.g. /home/user).
func NewContextDocSweeper(cfg *config.Config, home string) *ContextDocSweeper {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &ContextDocSweeper{
		hc:        hc,
		home:      home,
		confirmed: make(map[string]bool),
	}
}

// SweepContextDocReport summarises one sweep pass.
type SweepContextDocReport struct {
	Checked   int
	Generated int
	Skipped   int
	Failed    int
}

// Sweep iterates over items and generates context docs for any that do not
// have them yet. Items are processed sequentially to avoid hammering the
// GitHub API. Errors are non-fatal — each item is handled independently so
// one failure cannot block the rest.
func (s *ContextDocSweeper) Sweep(ctx context.Context, items []Item) SweepContextDocReport {
	var report SweepContextDocReport
	for _, item := range items {
		owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
		if !ok {
			report.Skipped++
			continue
		}
		key := item.Thread.String()

		// In-process cache: skip items we have already confirmed have docs
		// in this daemon run so we don't make repeated API calls.
		s.confirmedMu.Lock()
		alreadyDone := s.confirmed[key]
		s.confirmedMu.Unlock()
		if alreadyDone {
			report.Skipped++
			continue
		}

		// Cheap local check: if this issue already has its own _index.md it
		// is a top-level parent whose docs are up-to-date — skip the API call.
		if contextdoc.IndexExists(s.home, owner, repo, item.Thread.Number) {
			s.markConfirmed(key)
			report.Skipped++
			continue
		}

		report.Checked++
		res, err := contextdoc.SyncFromGitHub(ctx, s.hc, s.home, owner, repo, item.Thread.Number, false)
		if err != nil {
			var rlErr *contextdoc.RateLimitError
			if errors.As(err, &rlErr) {
				slog.WarnContext(ctx, "context doc sweep: GitHub rate limit hit, aborting sweep pass",
					"thread", key,
					"error", rlErr,
					"event", "bot.context_doc_sweep.rate_limited",
				)
				report.Failed++
				break
			}
			slog.WarnContext(ctx, "context doc sweep: sync failed",
				"thread", key,
				"error", err,
				"event", "bot.context_doc_sweep.failed",
			)
			report.Failed++
			continue
		}

		// Mark confirmed regardless of WroteIndex so subsequent ticks skip
		// the API call for this item (its parent's docs now exist on disk).
		s.markConfirmed(key)

		if res.WroteIndex {
			slog.InfoContext(ctx, "context doc sweep: generated context docs",
				"thread", key,
				"top_parent", res.TopLevel.Number,
				"sub_count", len(res.WroteSubIssue),
				"event", "bot.context_doc_sweep.generated",
			)
			report.Generated++
		} else {
			report.Skipped++
		}
	}
	return report
}

func (s *ContextDocSweeper) markConfirmed(key string) {
	s.confirmedMu.Lock()
	s.confirmed[key] = true
	s.confirmedMu.Unlock()
}
