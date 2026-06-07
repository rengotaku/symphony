package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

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

