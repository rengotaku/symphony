package bot

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// ProjectAttacher adds a newly created issue to the GitHub Projects v2 board
// and sets its Status to Backlog. Production wires a projectAttacherImpl
// (cmd/daemon.go) that calls FetchIssueNodeID + projects.Client.AddIssueToProject.
// Tests inject a fake that records calls.
type ProjectAttacher interface {
	AttachIssueToProject(ctx context.Context, owner, repo string, issueNumber int) error
}

// issueURLPattern matches GitHub issue URLs:
//
//	https://github.com/<owner>/<repo>/issues/<number>
//
// The pattern deliberately excludes anchor fragments (e.g. #issuecomment-*)
// so only the base issue URL is matched.
var issueURLPattern = regexp.MustCompile(`https://github\.com/([^/\s]+)/([^/\s]+)/issues/(\d+)(?:[^/\w]|$)`)

// ParseBoardIssueNumber extracts the issue number from a GitHub issue URL such
// as https://github.com/owner/repo/issues/123. Returns (0, false) when the
// URL cannot be parsed or does not match the expected pattern.
func ParseBoardIssueNumber(boardIssueURL string) (int, bool) {
	m := issueURLPattern.FindStringSubmatch(boardIssueURL)
	if m == nil {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[3], "%d", &n); err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ParseNewIssueNumbers extracts distinct issue numbers from replyText that
// belong to the given nameWithOwner (e.g. "owner/repo"). Only URLs whose
// owner and repo match nameWithOwner (case-insensitively) are returned; all
// other URLs are silently skipped. Duplicate numbers are deduplicated.
func ParseNewIssueNumbers(replyText, nameWithOwner string) []int {
	parts := strings.SplitN(nameWithOwner, "/", 2)
	if len(parts) != 2 {
		return nil
	}
	wantOwner, wantRepo := parts[0], parts[1]

	matches := issueURLPattern.FindAllStringSubmatch(replyText, -1)
	seen := make(map[int]bool)
	var out []int
	for _, m := range matches {
		if !strings.EqualFold(m[1], wantOwner) || !strings.EqualFold(m[2], wantRepo) {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(m[3], "%d", &n); err != nil || n <= 0 {
			continue
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// attachNewIssues is called after a successful command-board dispatch turn.
// It parses newly created issue numbers from replyText, then for each one
// calls d.projectAttacher.AttachIssueToProject. Failures are logged as
// warnings but do not abort the dispatch — attaching to the project is
// best-effort: the issue still exists and can be attached manually.
func (d *Dispatcher) attachNewIssues(ctx context.Context, ev MentionEvent, replyText string) {
	if d.projectAttacher == nil {
		return
	}
	owner, repo, ok := splitNameWithOwner(ev.Thread.NameWithOwner)
	if !ok {
		return
	}
	numbers := ParseNewIssueNumbers(replyText, ev.Thread.NameWithOwner)
	for _, n := range numbers {
		if err := d.projectAttacher.AttachIssueToProject(ctx, owner, repo, n); err != nil {
			slog.WarnContext(ctx, "bot dispatch: attach issue to project failed",
				"thread", ev.Thread.String(),
				"issue_number", n,
				"error", err,
			)
		} else {
			slog.InfoContext(ctx, "bot dispatch: attached issue to project with status Backlog",
				"thread", ev.Thread.String(),
				"issue_number", n,
				"event", "bot.dispatch.issue_attached",
			)
		}
	}
}
