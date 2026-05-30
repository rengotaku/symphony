package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
)

// InReviewCIDispatcher checks CI status for In Review PRs and injects ci.pass
// when CI is failing.
type InReviewCIDispatcher interface {
	Dispatch(ctx context.Context, item Item) error
}

// InReviewCIRunner implements InReviewCIDispatcher. It:
//  1. Finds the PR linked to an In Review issue via IssuePRLister.
//  2. Fetches the PR's head SHA via the GitHub REST API.
//  3. Checks CI status via the GitHub Actions runs API (checks: read
//     permission is unavailable to the App token — Actions API is the
//     permitted alternative per sandbox/CLAUDE.md).
//  4. When CI has completed with a non-success conclusion, submits a
//     synthetic MentionEvent with Body="ci.pass" to the mention sink.
//     The dispatcher's existing streaming + worktree-resolve path then
//     runs ci.pass inside the PR's worktree exactly as if the user had
//     posted "@s\nci.pass" on the PR.
type InReviewCIRunner struct {
	cfg           *config.Config
	hc            *http.Client
	sink          MentionSink
	issuePRLister IssuePRLister
	recorder      *detectionevent.Recorder
}

// NewInReviewCIRunner constructs an InReviewCIRunner. hc uses the classic
// token for GitHub REST reads; sink is the bot dispatcher that handles
// synthetic MentionEvents.
func NewInReviewCIRunner(cfg *config.Config, sink MentionSink, issuePRLister IssuePRLister) *InReviewCIRunner {
	return &InReviewCIRunner{
		cfg:           cfg,
		hc:            &http.Client{Transport: &classicTokenTransport{token: cfg.GetString("gh_classic_token")}},
		sink:          sink,
		issuePRLister: issuePRLister,
	}
}

// WithDetectionRecorder wires the detection lag recorder (#450). When non-nil
// the runner records synthetic mention injections in detection_events with
// kind="synthetic".
func (r *InReviewCIRunner) WithDetectionRecorder(rec *detectionevent.Recorder) *InReviewCIRunner {
	r.recorder = rec
	return r
}

// ghPR is the subset of the GitHub Pulls REST response needed by this runner.
type ghPR struct {
	Number int `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
	State string `json:"state"`
}

// ghActionsRunsPage is the top-level Actions runs list response.
type ghActionsRunsPage struct {
	WorkflowRuns []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"workflow_runs"`
}

// Dispatch implements InReviewCIDispatcher.
func (r *InReviewCIRunner) Dispatch(ctx context.Context, item Item) error {
	if item.StatusOptionID != config.StatusInReview {
		return nil
	}

	owner, repo, ok := splitNameWithOwner(item.Thread.NameWithOwner)
	if !ok {
		return fmt.Errorf("in_review_ci: invalid NameWithOwner %q", item.Thread.NameWithOwner)
	}

	prNumbers, err := r.issuePRLister.ListIssuePRsByThread(ctx, item.Thread.String())
	if err != nil {
		return fmt.Errorf("in_review_ci: list PRs for %s: %w", item.Thread.String(), err)
	}
	if len(prNumbers) == 0 {
		slog.DebugContext(ctx, "in_review_ci: no linked PRs, skipping",
			"thread", item.Thread.String())
		return nil
	}

	// Use the most recent (last) linked PR.
	prNumber := prNumbers[len(prNumbers)-1]

	pr, err := r.fetchPR(ctx, owner, repo, prNumber)
	if err != nil {
		return fmt.Errorf("in_review_ci: fetch PR %s/%s#%d: %w", owner, repo, prNumber, err)
	}
	if pr.State != "open" {
		slog.DebugContext(ctx, "in_review_ci: PR not open, skipping",
			"thread", item.Thread.String(), "pr", prNumber, "state", pr.State)
		return nil
	}

	failing, err := r.isCIFailing(ctx, owner, repo, pr.Head.SHA)
	if err != nil {
		return fmt.Errorf("in_review_ci: CI check for %s/%s sha=%s: %w", owner, repo, pr.Head.SHA, err)
	}
	if !failing {
		return nil
	}

	slog.InfoContext(ctx, "in_review_ci: CI failing, injecting ci.pass",
		"thread", item.Thread.String(),
		"pr", prNumber,
		"sha", pr.Head.SHA,
		"event", "bot.in_review_ci.inject")

	// Submit a synthetic mention so the dispatcher runs ci.pass in the PR's
	// worktree using the same streaming path as a real In Review mention.
	now := time.Now()
	ev := MentionEvent{
		Thread:             item.Thread,
		Source:             item.Thread,
		SourceKind:         SourceKindIssueConversation,
		AuthorLogin:        "system",
		Body:               "ci.pass",
		CreatedAt:          now,
		IssueTitle:         item.Title,
		ItemStatusOptionID: item.StatusOptionID,
		ProjectItemID:      item.ProjectItemID,
		AutoTriggered:      true,
	}

	// Record the synthetic mention in detection_events with kind="synthetic" so
	// the Detection Log shows bot-injected ci.pass triggers (#450).
	externalID := fmt.Sprintf("synthetic-%s-%d", item.Thread.String(), now.UnixNano())
	r.recorder.RecordSynthetic(ctx, item.Thread.String(), externalID, now, "bot.in_review_ci.inject", ev.Body)
	ev.DetectionKind = "synthetic"
	ev.DetectionExternalID = externalID

	return r.sink.Handle(ctx, ev)
}

func (r *InReviewCIRunner) fetchPR(ctx context.Context, owner, repo string, prNumber int) (*ghPR, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d", owner, repo, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d: %s", resp.StatusCode, body)
	}
	var pr ghPR
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &pr, nil
}

// isCIFailing returns true when all completed workflow runs for headSHA have a
// non-success conclusion. Returns false when any run is still queued/running,
// when there are no runs, or when all completed runs succeeded/were skipped.
func (r *InReviewCIRunner) isCIFailing(ctx context.Context, owner, repo, headSHA string) (bool, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/actions/runs?head_sha=%s&per_page=10",
		owner, repo, headSHA)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return false, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := r.hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return false, fmt.Errorf("GitHub Actions API %d: %s", resp.StatusCode, body)
	}

	var page ghActionsRunsPage
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return false, fmt.Errorf("decode: %w", err)
	}
	if len(page.WorkflowRuns) == 0 {
		return false, nil
	}

	// If any run is still queued or running, do not inject — wait until done.
	for _, run := range page.WorkflowRuns {
		switch run.Status {
		case "in_progress", "queued", "waiting", "requested", "pending":
			slog.DebugContext(ctx, "in_review_ci: CI still running, deferring",
				"owner", owner, "repo", repo, "sha", headSHA, "status", run.Status)
			return false, nil
		}
	}

	// At least one completed run with a failure conclusion → inject ci.pass.
	for _, run := range page.WorkflowRuns {
		if run.Status == "completed" {
			switch run.Conclusion {
			case "failure", "cancelled", "timed_out", "action_required":
				return true, nil
			}
		}
	}
	return false, nil
}
