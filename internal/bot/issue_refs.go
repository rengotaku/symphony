package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// ghIssueComment is one entry from the GitHub Issues comments REST response.
type ghIssueComment struct {
	ID        int64        `json:"id"`
	Body      string       `json:"body"`
	User      *commentUser `json:"user,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	HTMLURL   string       `json:"html_url"`
}

// commentUser is the trimmed `user` object on a comment.
type commentUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// syncCheckpointRe matches <!-- symphony:sync-checkpoint ts=<ISO8601> -->
var syncCheckpointRe = regexp.MustCompile(`<!-- symphony:sync-checkpoint ts=([^\s>]+) -->`)

// tasksLinkRe matches <!-- symphony:tasks-link comment_id=<N> ... -->
var tasksLinkRe = regexp.MustCompile(`<!-- symphony:tasks-link comment_id=(\d+)[^>]* -->`)

// ParseTasksLinkMarker extracts the comment_id from a
// <!-- symphony:tasks-link comment_id=NNN ... --> marker in body.
// Returns (0, false) when no such marker exists.
func ParseTasksLinkMarker(body string) (commentID int64, ok bool) {
	m := tasksLinkRe.FindStringSubmatch(body)
	if m == nil {
		return 0, false
	}
	var id int64
	_, err := fmt.Sscanf(m[1], "%d", &id)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ParseSyncCheckpoint extracts the timestamp from a
// <!-- symphony:sync-checkpoint ts=<ISO8601> --> marker in body.
// Returns (zero, false) when no such marker exists or it cannot be parsed.
func ParseSyncCheckpoint(body string) (ts time.Time, ok bool) {
	m := syncCheckpointRe.FindStringSubmatch(body)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// UpsertSyncCheckpoint replaces or appends a
// <!-- symphony:sync-checkpoint ts=<ISO8601> --> marker at the end of body.
// Only one such marker ever exists after this call.
func UpsertSyncCheckpoint(body string, ts time.Time) string {
	marker := fmt.Sprintf("<!-- symphony:sync-checkpoint ts=%s -->", ts.UTC().Format(time.RFC3339))
	if syncCheckpointRe.MatchString(body) {
		return syncCheckpointRe.ReplaceAllString(body, marker)
	}
	return body + "\n" + marker
}

// UpsertTasksLink replaces or appends a tasks-link HTML comment marker at the
// end of body. Only one such marker ever exists after this call.
func UpsertTasksLink(body string, commentID int64, generatedAt time.Time, model string) string {
	marker := fmt.Sprintf("<!-- symphony:tasks-link comment_id=%d generated_at=%s model=%s -->",
		commentID, generatedAt.UTC().Format(time.RFC3339), model)
	if tasksLinkRe.MatchString(body) {
		return tasksLinkRe.ReplaceAllString(body, marker)
	}
	return body + "\n" + marker
}

// UpsertTasksSection replaces or appends the ## Tasks section in body,
// pointing to the given commentID on the issue.
func UpsertTasksSection(body, owner, repo string, issueNumber int, commentID int64) string {
	commentURL := fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d",
		owner, repo, issueNumber, commentID)
	section := fmt.Sprintf("## Tasks\n[Tasks コメント](%s)", commentURL)

	// Look for existing ## Tasks section and replace it.
	const header = "## Tasks\n"
	if idx := strings.Index(body, header); idx >= 0 {
		// Find where the section ends (next ## or end of body).
		end := findSectionEnd(body, idx+len(header))
		return body[:idx] + section + "\n" + body[end:]
	}
	return body + "\n\n" + section
}

// findSectionEnd returns the index in body (starting from start) where the
// current section ends — i.e. the position of the next `## ` header or
// end-of-string.
func findSectionEnd(body string, start int) int {
	idx := strings.Index(body[start:], "\n## ")
	if idx < 0 {
		return len(body)
	}
	return start + idx + 1 // keep the newline before the next heading
}

// ghIssueBodyPayload is used to decode GET /repos/.../issues/{N} body field.
type ghIssueBodyPayload struct {
	Body string `json:"body"`
}

// ghIssueNodePayload is used to decode the node_id field from
// GET /repos/.../issues/{N}. node_id is the GraphQL global node ID required
// by addProjectV2ItemById mutations.
type ghIssueNodePayload struct {
	NodeID string `json:"node_id"`
}

// FetchIssueNodeID retrieves the GraphQL global node ID for a GitHub issue.
// The node ID is required to add the issue to a GitHub Projects v2 via the
// addProjectV2ItemById mutation.
func FetchIssueNodeID(ctx context.Context, hc *http.Client, owner, repo string, number int) (string, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d", owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch issue node ID: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return "", fmt.Errorf("GitHub API %d for %s/%s#%d: %s", resp.StatusCode, owner, repo, number, b)
	}
	var payload ghIssueNodePayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode issue node ID: %w", err)
	}
	if payload.NodeID == "" {
		return "", fmt.Errorf("GitHub API returned empty node_id for %s/%s#%d", owner, repo, number)
	}
	return payload.NodeID, nil
}

// FetchIssueBody retrieves the current body of a GitHub issue.
//
// Note: GitHub's Issues update endpoint does not support conditional requests
// (If-Match) on PATCH, so callers do not need an ETag for body updates.
func FetchIssueBody(ctx context.Context, hc *http.Client, owner, repo string, number int) (string, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d", owner, repo, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch issue: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return "", fmt.Errorf("GitHub API %d for %s/%s#%d: %s", resp.StatusCode, owner, repo, number, b)
	}
	var payload ghIssueBodyPayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode issue: %w", err)
	}
	return payload.Body, nil
}

// FetchIssueCommentsSince retrieves issue comments newer than since for the
// given issue number (using per_page=100, direction=asc).
func FetchIssueCommentsSince(ctx context.Context, hc *http.Client, owner, repo string, issueNumber int, since time.Time) ([]ghIssueComment, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d/comments?per_page=100&direction=asc",
		owner, repo, issueNumber)
	if !since.IsZero() {
		url += "&since=" + since.UTC().Format(time.RFC3339)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch comments: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return nil, fmt.Errorf("GitHub API %d for %s/%s#%d comments: %s", resp.StatusCode, owner, repo, issueNumber, b)
	}
	var comments []ghIssueComment
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		return nil, fmt.Errorf("decode comments: %w", err)
	}
	return comments, nil
}

// PatchIssueBody updates the body of a GitHub issue.
//
// GitHub's Issues update endpoint does not accept conditional headers
// (If-Match) on PATCH — supplying them returns HTTP 400 "Conditional request
// headers are not allowed in unsafe requests" — so this function never sends
// one. Concurrency is therefore last-write-wins.
func PatchIssueBody(ctx context.Context, hc *http.Client, owner, repo string, number int, newBody string) error {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/%d", owner, repo, number)

	payload, err := json.Marshal(map[string]string{"body": newBody})
	if err != nil {
		return fmt.Errorf("marshal body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("patch issue: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
		return fmt.Errorf("patch issue %s/%s#%d: HTTP %d body=%s", owner, repo, number, resp.StatusCode, b)
	}
	return nil
}
