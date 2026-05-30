package bot

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
)

// RocketReadyWarnedMarker is the HTML comment appended to an issue body when
// the bot has already posted the "move to Backlog first" guide comment (#255).
// Its presence prevents duplicate comments across poll ticks (idempotency guard).
const RocketReadyWarnedMarker = "<!-- symphony:rocket-ready-warned -->"

// rocketReadyWarnedRe matches RocketReadyWarnedMarker anywhere in the body.
var rocketReadyWarnedRe = regexp.MustCompile(`<!-- symphony:rocket-ready-warned -->`)

// HasRocketReadyWarnedMarker reports whether body already contains the
// warned marker.
func HasRocketReadyWarnedMarker(body string) bool {
	return rocketReadyWarnedRe.MatchString(body)
}

// UpsertRocketReadyWarnedMarker appends the warned marker to body when absent.
// Idempotent: returns body unchanged when the marker is already present.
func UpsertRocketReadyWarnedMarker(body string) string {
	if HasRocketReadyWarnedMarker(body) {
		return body
	}
	if body == "" {
		return RocketReadyWarnedMarker
	}
	trimmed := strings.TrimRight(body, "\n")
	return trimmed + "\n\n" + RocketReadyWarnedMarker
}

// ReadyRocketDispatcher dispatches the 🚀 guide-comment path for a Ready item.
type ReadyRocketDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// ReadyRocketRunner implements ReadyRocketDispatcher. When a Ready item has a
// 🚀 reaction from an allowed user, it posts a one-time guide comment asking
// the user to move the issue back to Backlog before re-applying the reaction.
// The comment is suppressed on subsequent ticks via RocketReadyWarnedMarker.
type ReadyRocketRunner struct {
	cfg       *config.Config
	hc        *http.Client
	poster    CommentPoster
	detection *detectionevent.Recorder
}

// NewReadyRocketRunner creates a ReadyRocketRunner.
func NewReadyRocketRunner(cfg *config.Config, poster CommentPoster) *ReadyRocketRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &ReadyRocketRunner{
		cfg:    cfg,
		hc:     hc,
		poster: poster,
	}
}

// WithHTTPClient overrides the HTTP client (used by tests against httptest).
func (r *ReadyRocketRunner) WithHTTPClient(hc *http.Client) *ReadyRocketRunner {
	r.hc = hc
	return r
}

// WithDetectionRecorder attaches a detection lag recorder.
func (r *ReadyRocketRunner) WithDetectionRecorder(d *detectionevent.Recorder) *ReadyRocketRunner {
	r.detection = d
	return r
}

// Dispatch implements ReadyRocketDispatcher.
func (r *ReadyRocketRunner) Dispatch(ctx context.Context, item Item) error {
	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("ready rocket: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	allowed := resolveAllowedAuthors(r.cfg.GetStringSlice("bot.allowed_authors"), owner)

	reactions, err := FetchIssueReactions(ctx, r.hc, owner, repo, item.Thread.Number)
	if err != nil {
		return fmt.Errorf("ready rocket: fetch reactions: %w", err)
	}
	r.recordReactions(ctx, reactions, item.Thread.NameWithOwner, item.Thread.Number, allowed)
	trigger := firstAllowedRocketReaction(reactions, allowed)
	if trigger == nil {
		return nil
	}
	triggerID := fmt.Sprintf("%d", trigger.ID)
	r.detection.RecordStarted(ctx, "reaction", triggerID)
	defer r.detection.RecordCompleted(ctx, "reaction", triggerID)

	body, err := FetchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number)
	if err != nil {
		return fmt.Errorf("ready rocket: fetch body: %w", err)
	}
	if HasRocketReadyWarnedMarker(body) {
		slog.DebugContext(ctx, "ready rocket: warned marker already present, skipping",
			"item", item.ProjectItemID, "thread", item.Thread.String())
		return nil
	}

	msg := "この issue は既に **Ready** 状態です。" +
		"🚀 fast-path を使うには、一度 **Backlog** に戻してから 🚀 reaction を付け直してください。"
	if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
		return fmt.Errorf("ready rocket: post guide comment: %w", postErr)
	}

	newBody := UpsertRocketReadyWarnedMarker(body)
	if err := PatchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number, newBody); err != nil {
		slog.WarnContext(ctx, "ready rocket: patch body for warned marker failed — next tick may re-post comment",
			"item", item.ProjectItemID, "thread", item.Thread.String(), "error", err)
		return err
	}

	slog.InfoContext(ctx, "ready rocket: guide comment posted and warned marker added",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.ready_rocket.warned",
	)
	return nil
}

// recordReactions records all reactions into the detection_events table and sets
// skip_reason for reactions that will not trigger dispatch (#449):
//   - "not_rocket_reaction" — non-🚀 reactions
//   - "reactor_not_allowed" — 🚀 from a user not in the allowlist
//   - "duplicate_rocket"    — 🚀 from an allowed user, but the first allowed 🚀 was already seen
func (r *ReadyRocketRunner) recordReactions(ctx context.Context, reactions []ghReaction, nameWithOwner string, issueNumber int, allowed []string) {
	if r.detection == nil {
		return
	}
	threadKey := fmt.Sprintf("%s#%d", nameWithOwner, issueNumber)
	firstRocketSeen := false
	for _, rx := range reactions {
		if rx.ID == 0 || rx.CreatedAt.IsZero() {
			continue
		}
		var login string
		if rx.User != nil {
			login = rx.User.Login
		}
		rxID := fmt.Sprintf("%d", rx.ID)
		r.detection.RecordReaction(ctx, threadKey, rxID, rx.CreatedAt, "issues.FetchReactions", rx.Content, login)

		var skipReason string
		switch {
		case rx.Content != RocketReaction:
			skipReason = "not_rocket_reaction"
		case !authorAllowed(login, allowed):
			skipReason = "reactor_not_allowed"
		case firstRocketSeen:
			skipReason = "duplicate_rocket"
		default:
			firstRocketSeen = true
		}
		r.detection.RecordSkipReason(ctx, "reaction", rxID, skipReason)
	}
}
