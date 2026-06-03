package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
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
