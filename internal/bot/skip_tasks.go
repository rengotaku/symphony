package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
)

// SkipTasksMarker is the HTML comment marker appended to an issue body to
// signal that the impl runner should skip the Tasks phase and use the issue
// body directly as the implementation spec (#206).
const SkipTasksMarker = "<!-- symphony:skip-tasks -->"

// skipTasksRe matches the SkipTasksMarker anywhere in the body.
var skipTasksRe = regexp.MustCompile(`<!-- symphony:skip-tasks -->`)

// HasSkipTasksMarker reports whether body contains the skip-tasks marker.
func HasSkipTasksMarker(body string) bool {
	return skipTasksRe.MatchString(body)
}

// RemoveSkipTasksMarker removes the skip-tasks marker from body. Returns body
// unchanged when the marker is absent. Used by the Marker Eraser (#334) to
// undo a manually-inserted marker before the 🚀 reaction check runs.
func RemoveSkipTasksMarker(body string) string {
	removed := skipTasksRe.ReplaceAllString(body, "")
	return strings.TrimRight(removed, "\n")
}

// UpsertSkipTasksMarker appends the skip-tasks marker to body when absent.
// Idempotent: returns body unchanged when the marker is already present.
func UpsertSkipTasksMarker(body string) string {
	if HasSkipTasksMarker(body) {
		return body
	}
	if body == "" {
		return SkipTasksMarker
	}
	// Trim trailing whitespace to avoid runaway blank lines after repeat edits.
	trimmed := strings.TrimRight(body, "\n")
	return trimmed + "\n\n" + SkipTasksMarker
}

// RocketReaction is the GitHub Reactions API "rocket" content type.
const RocketReaction = "rocket"

// ghReaction is one entry from GET /repos/{o}/{r}/issues/{n}/reactions.
type ghReaction struct {
	ID        int64        `json:"id"`
	Content   string       `json:"content"`
	User      *commentUser `json:"user,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
}

// FetchIssueReactions returns all reactions on a GitHub issue body.
func FetchIssueReactions(ctx context.Context, hc *http.Client, owner, repo string, number int) ([]ghReaction, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/reactions?per_page=100",
		owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch reactions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d for %s/%s#%d reactions: %s",
			resp.StatusCode, owner, repo, number, b)
	}
	var out []ghReaction
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode reactions: %w", err)
	}
	return out, nil
}

// firstAllowedRocketReaction returns the first 🚀 reaction from an allowed author, or nil.
func firstAllowedRocketReaction(reactions []ghReaction, allowedAuthors []string) *ghReaction {
	for i := range reactions {
		r := &reactions[i]
		if r.Content != RocketReaction {
			continue
		}
		if r.User == nil {
			continue
		}
		if authorAllowed(r.User.Login, allowedAuthors) {
			return r
		}
	}
	return nil
}

// HasAllowedRocketReaction reports whether any 🚀 reaction belongs to an
// author in allowedAuthors (case-insensitive logins, "@" already stripped).
func HasAllowedRocketReaction(reactions []ghReaction, allowedAuthors []string) bool {
	return firstAllowedRocketReaction(reactions, allowedAuthors) != nil
}

// BacklogRocketDispatcher dispatches the Phase 1 fast-path for a Backlog item
// that has been opted-in via a 🚀 reaction on the issue body (#206).
type BacklogRocketDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// BacklogRocketProjectUpdater is the slice of project-status mutation the
// Phase 1 runner depends on. Reuses the same shape used by the legacy
// First-thing project updater (now /retry's StatusFlipper) so cmd/daemon
// can wire the same adapter.
type BacklogRocketProjectUpdater interface {
	FlipStatus(ctx context.Context, itemID, optionID string) error
}

// BacklogRocketRunner implements BacklogRocketDispatcher.
//  1. Fetches reactions on the issue body. When no 🚀 reaction from an allowed
//     user exists, no-op.
//  2. Fetches the current issue body. When it already contains the skip-tasks
//     marker, no-op (idempotent — prevents a second Backlog→Ready flip if the
//     user re-flips manually).
//  3. PATCHes the body to append the skip-tasks marker.
//  4. Flips Project v2 status Backlog → Ready.
//  5. When the issue body is empty, still appends the marker and flips, but
//     also posts an "empty_issue_body" failure comment so the operator knows
//     to fix it before re-flipping.
type BacklogRocketRunner struct {
	cfg       *config.Config
	hc        *http.Client
	poster    CommentPoster
	updater   BacklogRocketProjectUpdater
	events    *EventRecorder
	detection *detectionevent.Recorder

	// nowFn lets tests freeze timestamps in log lines.
	nowFn func() time.Time
}

// NewBacklogRocketRunner wires the Phase 1 runner. hc must already be
// authenticated for REST (classic token); poster posts the empty-body warning
// comment via the App installation token.
func NewBacklogRocketRunner(cfg *config.Config, poster CommentPoster, updater BacklogRocketProjectUpdater) *BacklogRocketRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &BacklogRocketRunner{
		cfg:     cfg,
		hc:      hc,
		poster:  poster,
		updater: updater,
		nowFn:   time.Now,
	}
}

// WithEventRecorder attaches a bot_events recorder.
func (r *BacklogRocketRunner) WithEventRecorder(ev *EventRecorder) *BacklogRocketRunner {
	r.events = ev
	return r
}

// WithDetectionRecorder attaches a detection lag recorder.
func (r *BacklogRocketRunner) WithDetectionRecorder(d *detectionevent.Recorder) *BacklogRocketRunner {
	r.detection = d
	return r
}

// WithHTTPClient overrides the HTTP client (used by tests against httptest).
func (r *BacklogRocketRunner) WithHTTPClient(hc *http.Client) *BacklogRocketRunner {
	r.hc = hc
	return r
}

// Dispatch implements BacklogRocketDispatcher.
func (r *BacklogRocketRunner) Dispatch(ctx context.Context, item Item) error {
	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("backlog rocket: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	allowed := resolveAllowedAuthors(r.cfg.GetStringSlice("bot.allowed_authors"), owner)

	// #300 / #334: fetch body and reactions in parallel. Body is always waited
	// on — the #334 Marker Eraser needs it regardless of 🚀 presence, so the
	// earlier cancel-on-no-rocket optimisation is removed in favour of always
	// completing the fetch.
	type bodyResult struct {
		body string
		err  error
	}
	bodyCh := make(chan bodyResult, 1)
	go func() {
		body, err := FetchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number)
		bodyCh <- bodyResult{body, err}
	}()

	reactions, err := FetchIssueReactions(ctx, r.hc, owner, repo, item.Thread.Number)
	if err != nil {
		return fmt.Errorf("backlog rocket: fetch reactions: %w", err)
	}
	r.recordReactions(ctx, reactions, item.Thread.NameWithOwner, item.Thread.Number, allowed)

	// Wait for body (needed for Marker Eraser even when no 🚀 is present).
	res := <-bodyCh
	if res.err != nil {
		return fmt.Errorf("backlog rocket: fetch body: %w", res.err)
	}
	body := res.body

	// #334: Marker Eraser — remove a manually-inserted skip-tasks marker.
	// The marker is considered manual when no bot_events exist for this thread
	// (i.e., the bot has never touched this issue before). A bot-added marker
	// is always accompanied by a recorded event, so HasAnyEvent distinguishes
	// the two cases. If HasAnyEvent itself errors we skip erasure to avoid
	// incorrectly removing a legitimately-added marker.
	hasEvents, evErr := r.events.HasAnyEvent(ctx, item.Thread)
	if evErr != nil {
		slog.WarnContext(ctx, "backlog rocket: marker eraser HasAnyEvent failed — skipping erasure",
			"thread", item.Thread.String(), "error", evErr)
	}
	if evErr == nil && !hasEvents && HasSkipTasksMarker(body) {
		newBody := RemoveSkipTasksMarker(body)
		if patchErr := PatchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number, newBody); patchErr != nil {
			slog.WarnContext(ctx, "backlog rocket: marker eraser PATCH failed",
				"thread", item.Thread.String(), "error", patchErr)
		} else {
			body = newBody
			msg := "⚠️ issue body に `<!-- symphony:skip-tasks -->` が手動で挿入されていたため自動除去しました。\n\n" +
				"この内部マーカーは bot が 🚀 reaction を受理した際に自動付与するものです。" +
				"🚀 reaction を付けると bot が自動で Backlog→Ready に進みます。"
			if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
				slog.WarnContext(ctx, "backlog rocket: marker eraser notification post failed",
					"thread", item.Thread.String(), "error", postErr)
			}
			r.events.Record(ctx, item.Thread, "bot.marker_eraser.applied", WithEventActor("bot"))
			slog.InfoContext(ctx, "backlog rocket: marker eraser applied",
				"item", item.ProjectItemID,
				"thread", item.Thread.String(),
				"event", "bot.marker_eraser.applied",
			)
		}
	}

	trigger := firstAllowedRocketReaction(reactions, allowed)
	if trigger == nil {
		return nil
	}
	triggerID := fmt.Sprintf("%d", trigger.ID)
	r.detection.RecordStarted(ctx, "reaction", triggerID)
	defer r.detection.RecordCompleted(ctx, "reaction", triggerID)

	// #359: Idempotent guard — if the skip-tasks marker is already in the body,
	// check whether the Backlog→Ready flip was also recorded in DB.
	//
	// Three cases:
	//   (a) marker + flip event → fully done, return nil.
	//   (b) marker but no flip event → prior tick patched the body but FlipStatus
	//       failed before events.Record ran; retry the flip without re-patching.
	//   (c) no marker → first dispatch; fall through to full path below.
	if HasSkipTasksMarker(body) {
		hasFlip, err := r.events.HasEventOfType(ctx, item.Thread, "bot.backlog_rocket.flip")
		if err != nil {
			slog.WarnContext(ctx, "backlog rocket: flip event check failed — skipping to avoid re-patch",
				"item", item.ProjectItemID, "error", err)
			return nil
		}
		if hasFlip {
			slog.DebugContext(ctx, "backlog rocket: marker and flip already recorded, skipping",
				"item", item.ProjectItemID, "thread", item.Thread.String())
			return nil
		}
		// Case (b): marker present but flip not yet recorded — retry flip only.
		slog.InfoContext(ctx, "backlog rocket: marker present but flip not recorded — retrying flip",
			"item", item.ProjectItemID, "thread", item.Thread.String())
		return r.doFlipAndRecord(ctx, item, false)
	}

	// #257: post ack comment immediately after 🚀 is confirmed so the user
	// knows the daemon received the reaction before the flip takes effect.
	ackMsg := "🚀 reaction を受理しました。実装を開始します。処理中です。"
	if postErr := r.poster.Post(ctx, item.Thread, ackMsg); postErr != nil {
		slog.WarnContext(ctx, "backlog rocket: ack comment post failed",
			"item", item.ProjectItemID, "error", postErr)
		// non-fatal: continue with body patch and status flip
	}

	emptyBody := strings.TrimSpace(body) == ""
	newBody := UpsertSkipTasksMarker(body)

	if err := PatchIssueBody(ctx, r.hc, owner, repo, item.Thread.Number, newBody); err != nil {
		return fmt.Errorf("backlog rocket: patch body: %w", err)
	}

	// #359: Record marker_added event immediately after body PATCH so the
	// Marker Eraser (which checks HasAnyEvent) does not remove this bot-added
	// marker on subsequent ticks even when the FlipStatus call below fails.
	r.events.Record(ctx, item.Thread, "bot.backlog_rocket.marker_added", WithEventActor("bot"))

	return r.doFlipAndRecord(ctx, item, emptyBody)
}

// doFlipAndRecord flips the project item status to Ready and records the
// bot.backlog_rocket.flip event. emptyBody controls the empty-body warning post.
// When updater is nil the flip is skipped with a warning (no error).
func (r *BacklogRocketRunner) doFlipAndRecord(ctx context.Context, item Item, emptyBody bool) error {
	if r.updater == nil {
		slog.WarnContext(ctx, "backlog rocket: no project updater wired — marker added but status not flipped",
			"item", item.ProjectItemID, "thread", item.Thread.String())
		return nil
	}
	if err := r.updater.FlipStatus(ctx, item.ProjectItemID, r.cfg.GetString("status_ready_id")); err != nil {
		return fmt.Errorf("backlog rocket: flip status to Ready: %w", err)
	}

	slog.InfoContext(ctx, "backlog rocket: skip-tasks marker added and flipped to Ready",
		"item", item.ProjectItemID,
		"thread", item.Thread.String(),
		"event", "bot.backlog_rocket.flip",
		"empty_body", emptyBody,
	)
	r.events.Record(ctx, item.Thread, "bot.backlog_rocket.flip", WithEventActor("bot"))

	if emptyBody {
		msg := "⚠️ 🚀 reaction を検知しましたが、issue body が空です。" +
			"実装に必要な仕様を本文に記述したうえで再度 🚀 reaction を付け直してください。"
		if postErr := r.poster.Post(ctx, item.Thread, msg); postErr != nil {
			slog.WarnContext(ctx, "backlog rocket: empty body warning post failed",
				"item", item.ProjectItemID, "error", postErr)
		}
	}

	return nil
}

// DeleteIssueReaction removes a single reaction from a GitHub issue body.
func DeleteIssueReaction(ctx context.Context, hc *http.Client, owner, repo string, number int, reactionID int64) error {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/reactions/%d",
		owner, repo, number, reactionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("delete reaction: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return fmt.Errorf("GitHub API %d for %s/%s#%d reactions/%d: %s",
			resp.StatusCode, owner, repo, number, reactionID, b)
	}
	return nil
}

// ReadyRollbackRunner implements runner.ReadyRollbackHandler. When a Ready item
// has no skip-tasks marker, it posts a guide comment instructing the user to
// apply the 🚀 reaction from Backlog, and records the rollback event.
type ReadyRollbackRunner struct {
	poster CommentPoster
	events *EventRecorder
}

// NewReadyRollbackRunner creates a ReadyRollbackRunner.
func NewReadyRollbackRunner(poster CommentPoster, events *EventRecorder) *ReadyRollbackRunner {
	return &ReadyRollbackRunner{poster: poster, events: events}
}

// Rollback implements runner.ReadyRollbackHandler.
// Returns (true, nil) when rollback was performed for the first time, (false, nil)
// when the idempotency guard prevents a repeat (bot.ready_rollback.applied already
// recorded), or (false, err) on failure.
//
// Callers (runner.handleNoMarkerRollback) treat both performed=true and
// performed=false (no error) as "flip to Backlog". The guard-fire case means the
// item was re-raised to Ready without a marker for the second time; the runner still
// returns ErrRolledBackToBacklog so the poller flips it back to Backlog without
// posting a duplicate comment.
func (r *ReadyRollbackRunner) Rollback(ctx context.Context, nameWithOwner string, issueNumber int) (bool, error) {
	thread := ThreadKey{NameWithOwner: nameWithOwner, Number: issueNumber}

	hasRollback, err := r.events.HasEventOfType(ctx, thread, "bot.ready_rollback.applied")
	if err != nil {
		slog.WarnContext(ctx, "ready rollback: idempotency check failed — skipping to avoid loop",
			"thread", thread.String(), "error", err)
		return false, fmt.Errorf("ready rollback: check idempotency: %w", err)
	}
	if hasRollback {
		slog.DebugContext(ctx, "ready rollback: already applied, skipping",
			"thread", thread.String())
		return false, nil
	}

	msg := "🚀 reaction が無い状態で Ready に遷移したため、自動で Backlog に戻しました。\n\n" +
		"実装を開始するには issue 本文に 🚀 reaction を付けてください。" +
		"bot が自動で Backlog → Ready に遷移し、実装を開始します。"
	if postErr := r.poster.Post(ctx, thread, msg); postErr != nil {
		return false, fmt.Errorf("ready rollback: post guide comment: %w", postErr)
	}

	r.events.Record(ctx, thread, "bot.ready_rollback.applied", WithEventActor("bot"))
	slog.InfoContext(ctx, "ready rollback: applied",
		"thread", thread.String(),
		"event", "bot.ready_rollback.applied",
	)
	return true, nil
}

// FailedResetRunner implements symphony.FailedResetHandler. When a run
// transitions to Failed and the issue was started via the 🚀 fast-path
// (skip-tasks marker present), it deletes the 🚀 reaction, removes the
// skip-tasks marker, records a reset event, and posts a notification.
type FailedResetRunner struct {
	cfg          *config.Config
	hc           *http.Client
	poster       CommentPoster
	events       *EventRecorder
	findOpenPRFn func(ctx context.Context, repoNameWithOwner string, issueNumber int) (prURL string, err error)
}

// defaultFindOpenPR calls `gh pr list` and returns the URL of the first open
// PR whose head branch matches the feat/issue-<N>-* naming convention, or ""
// when none exist. Errors are returned so the caller can fall back to normal
// reset behaviour (#583).
func defaultFindOpenPR(ctx context.Context, repoNameWithOwner string, issueNumber int) (string, error) {
	args := []string{
		"pr", "list",
		"--repo", repoNameWithOwner,
		"--state", "open",
		"--json", "url,headRefName",
		"--limit", "100",
	}
	out, err := exec.CommandContext(ctx, "gh", args...).Output() //nolint:gosec // args are statically constructed, no user input
	if err != nil {
		return "", fmt.Errorf("gh pr list: %w", err)
	}
	var prs []struct {
		URL         string `json:"url"`
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return "", fmt.Errorf("parse gh output: %w", err)
	}
	prefix := fmt.Sprintf("feat/issue-%d-", issueNumber)
	for _, pr := range prs {
		if strings.HasPrefix(pr.HeadRefName, prefix) {
			return pr.URL, nil
		}
	}
	return "", nil
}

// NewFailedResetRunner creates a FailedResetRunner.
func NewFailedResetRunner(cfg *config.Config, poster CommentPoster, events *EventRecorder) *FailedResetRunner {
	hc := &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}}
	return &FailedResetRunner{cfg: cfg, hc: hc, poster: poster, events: events, findOpenPRFn: defaultFindOpenPR}
}

// WithHTTPClient overrides the HTTP client (used by tests against httptest).
func (r *FailedResetRunner) WithHTTPClient(hc *http.Client) *FailedResetRunner {
	r.hc = hc
	return r
}

// WithFindOpenPRFn overrides the PR-detection function (used by tests).
func (r *FailedResetRunner) WithFindOpenPRFn(fn func(ctx context.Context, repoNameWithOwner string, issueNumber int) (string, error)) *FailedResetRunner {
	r.findOpenPRFn = fn
	return r
}

// ResetOnFailed implements symphony.FailedResetHandler.
func (r *FailedResetRunner) ResetOnFailed(ctx context.Context, nameWithOwner string, issueNumber int) error {
	owner, repo, ok := splitNameWithOwner(nameWithOwner)
	if !ok {
		return fmt.Errorf("failed reset: invalid NameWithOwner %q", nameWithOwner)
	}
	thread := ThreadKey{NameWithOwner: nameWithOwner, Number: issueNumber}

	body, err := FetchIssueBody(ctx, r.hc, owner, repo, issueNumber)
	if err != nil {
		return fmt.Errorf("failed reset: fetch body: %w", err)
	}
	if !HasSkipTasksMarker(body) {
		slog.DebugContext(ctx, "failed reset: no skip-tasks marker — skipping (not a 🚀 fast-path run)",
			"thread", thread.String())
		return nil
	}

	// If an open PR already exists for this issue, the work is substantially
	// complete. Preserve the marker and reaction so that the auto-retry path
	// can reuse the existing worktree via reuseExistingImplWorktree (#583).
	if prURL, prErr := r.findOpenPRFn(ctx, nameWithOwner, issueNumber); prErr != nil {
		slog.WarnContext(ctx, "failed reset: PR existence check failed — falling back to reset",
			"thread", thread.String(), "error", prErr)
	} else if prURL != "" {
		slog.InfoContext(ctx, "failed reset: open PR exists — skipping marker/reaction removal to allow auto-retry to reuse worktree",
			"thread", thread.String(), "pr_url", prURL)
		return nil
	}

	allowed := resolveAllowedAuthors(r.cfg.GetStringSlice("bot.allowed_authors"), owner)
	reactions, fetchErr := FetchIssueReactions(ctx, r.hc, owner, repo, issueNumber)
	if fetchErr != nil {
		slog.WarnContext(ctx, "failed reset: fetch reactions failed — continuing with marker removal",
			"thread", thread.String(), "error", fetchErr)
	} else if trigger := firstAllowedRocketReaction(reactions, allowed); trigger != nil {
		if delErr := DeleteIssueReaction(ctx, r.hc, owner, repo, issueNumber, trigger.ID); delErr != nil {
			slog.WarnContext(ctx, "failed reset: delete reaction failed — continuing",
				"thread", thread.String(), "error", delErr)
		} else {
			slog.InfoContext(ctx, "failed reset: 🚀 reaction deleted",
				"thread", thread.String(), "reaction_id", trigger.ID)
		}
	}

	newBody := RemoveSkipTasksMarker(body)
	if patchErr := PatchIssueBody(ctx, r.hc, owner, repo, issueNumber, newBody); patchErr != nil {
		slog.WarnContext(ctx, "failed reset: marker removal PATCH failed — continuing",
			"thread", thread.String(), "error", patchErr)
	} else {
		slog.InfoContext(ctx, "failed reset: skip-tasks marker removed", "thread", thread.String())
	}

	r.events.Record(ctx, thread, "bot.backlog_rocket.reset", WithEventActor("bot"))

	msg := "failed status のため 🚀 reaction を自動で外しました。再実行するには issue 本文に 🚀 reaction を付け直してください。"
	if postErr := r.poster.Post(ctx, thread, msg); postErr != nil {
		slog.WarnContext(ctx, "failed reset: notification comment post failed",
			"thread", thread.String(), "error", postErr)
	}

	slog.InfoContext(ctx, "failed reset: applied",
		"thread", thread.String(),
		"event", "bot.backlog_rocket.reset",
	)
	return nil
}

// recordReactions records all reactions into the detection_events table and sets
// skip_reason for reactions that will not trigger dispatch (#449):
//   - "not_rocket_reaction" — non-🚀 reactions (heart, eyes, +1, etc.)
//   - "reactor_not_allowed" — 🚀 from a user not in the allowlist
//   - "duplicate_rocket"    — 🚀 from an allowed user, but the first allowed 🚀 was already seen
func (r *BacklogRocketRunner) recordReactions(ctx context.Context, reactions []ghReaction, nameWithOwner string, issueNumber int, allowed []string) {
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
