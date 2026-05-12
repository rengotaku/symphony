// Package logview provides helpers for finding and displaying symphony run logs.
package logview

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"symphony/internal/metrics"
)

var issueNumRe = regexp.MustCompile(`issue-(\d+)`)

// FindLatestLog returns the path to the most recent main log file for the given
// branch name or item-id prefix. home is os.UserHomeDir().
func FindLatestLog(ctx context.Context, branch, home string) (string, error) {
	logsDir := filepath.Join(home, ".config", "symphony", "logs")

	// Accept item-id prefix directly
	if strings.HasPrefix(branch, "PVTI_") {
		return latestLogForItem(logsDir, branch)
	}

	// Try: branch → worktree → issue URL → metrics DB → item-id
	if itemID, err := resolveViaWorktree(ctx, branch, home); err == nil && itemID != "" {
		if p, err := latestLogForItem(logsDir, itemID); err == nil {
			return p, nil
		}
	}

	// Fallback: issue number → metrics DB
	m := issueNumRe.FindStringSubmatch(branch)
	if m == nil {
		return "", fmt.Errorf("cannot determine log for %q: no issue number in branch name", branch)
	}
	dbPath := filepath.Join(home, ".config", "symphony", "metrics.db")
	store, err := metrics.Open(dbPath)
	if err != nil {
		return "", fmt.Errorf("open metrics db: %w", err)
	}
	defer func() { _ = store.Close() }()

	itemID, err := store.ItemIDForIssueNumber(ctx, m[1])
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("no metrics record found for issue number %s", m[1])
		}
		return "", fmt.Errorf("metrics lookup: %w", err)
	}
	return latestLogForItem(logsDir, itemID)
}

// ItemPrefixFromPath returns the item-id prefix from a log file path
// (everything before the unix timestamp suffix).
// e.g. "PVTI_abc-1234567890.log" → "PVTI_abc"
func ItemPrefixFromPath(logPath string) string {
	base := filepath.Base(logPath)
	base = strings.TrimSuffix(base, ".log")
	// strip trailing "-<digits>"
	if idx := strings.LastIndex(base, "-"); idx >= 0 {
		if isAllDigits(base[idx+1:]) {
			return base[:idx]
		}
	}
	return base
}

// LatestLogPathForItem returns the most recently modified main .log file path
// for the given item-id prefix (proxy/debug files excluded). Returns "" with
// no error when no matching file exists — used by the web API (#7) where a
// missing log is a normal state, not a failure.
//
// logsDir is the absolute path to ~/.config/symphony/logs.
func LatestLogPathForItem(logsDir, itemID string) (string, error) {
	if itemID == "" {
		return "", nil
	}
	if _, err := os.Stat(logsDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	p, err := latestLogForItem(logsDir, itemID)
	if err != nil {
		// latestLogForItem returns a descriptive error for "no files"; suppress
		// that case so callers can treat empty-string as "no log".
		if strings.Contains(err.Error(), "no log files found") || strings.Contains(err.Error(), "no readable log files") {
			return "", nil
		}
		return "", err
	}
	return p, nil
}

// FindNewerLog returns a log path newer than currentPath for the same item prefix,
// or "" if no newer file exists.
func FindNewerLog(logsDir, itemPrefix, currentPath string) (string, error) {
	latest, err := latestLogForItem(logsDir, itemPrefix)
	if err != nil || latest == currentPath {
		return "", nil
	}
	ci, err1 := os.Stat(currentPath)
	li, err2 := os.Stat(latest)
	if err1 != nil || err2 != nil {
		return "", nil
	}
	if li.ModTime().After(ci.ModTime()) {
		return latest, nil
	}
	return "", nil
}

// latestLogForItem returns the most recently modified .log file whose name
// starts with itemPrefix (excluding proxy and debug files).
func latestLogForItem(logsDir, itemPrefix string) (string, error) {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return "", fmt.Errorf("read logs dir: %w", err)
	}

	var candidates []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, itemPrefix) {
			continue
		}
		if strings.HasSuffix(name, "-proxy.log") || strings.HasSuffix(name, "-debug.txt") {
			continue
		}
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		candidates = append(candidates, filepath.Join(logsDir, name))
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no log files found for item %q", itemPrefix)
	}

	type fileInfo struct {
		path    string
		modTime time.Time
	}
	var statted []fileInfo
	for _, c := range candidates {
		fi, err := os.Stat(c)
		if err != nil {
			continue
		}
		statted = append(statted, fileInfo{path: c, modTime: fi.ModTime()})
	}
	if len(statted) == 0 {
		return "", fmt.Errorf("no readable log files found for item %q", itemPrefix)
	}
	sort.Slice(statted, func(i, j int) bool {
		return statted[i].modTime.After(statted[j].modTime)
	})
	return statted[0].path, nil
}

// resolveViaWorktree finds the item-id by locating the worktree for branch,
// extracting the issue URL, and looking up the metrics DB.
func resolveViaWorktree(ctx context.Context, branch, home string) (string, error) {
	slug := strings.ReplaceAll(branch, "/", "-")
	pattern := filepath.Join(home, "Workspace", "*", "*--"+slug)
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return "", fmt.Errorf("no worktree found for %q", branch)
	}

	worktreePath := matches[0]
	rawURL, err := exec.CommandContext(ctx, "git", "-C", worktreePath, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", fmt.Errorf("git remote: %w", err)
	}
	nameWithOwner := parseNameWithOwner(strings.TrimSpace(string(rawURL)))
	if nameWithOwner == "" {
		return "", fmt.Errorf("cannot parse remote URL: %s", strings.TrimSpace(string(rawURL)))
	}

	m := issueNumRe.FindStringSubmatch(branch)
	if m == nil {
		return "", fmt.Errorf("no issue number in branch: %s", branch)
	}
	issueURL := fmt.Sprintf("https://github.com/%s/issues/%s", nameWithOwner, m[1])

	dbPath := filepath.Join(home, ".config", "symphony", "metrics.db")
	store, err := metrics.Open(dbPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = store.Close() }()

	return store.ItemIDForIssueURL(ctx, issueURL)
}

// parseNameWithOwner extracts "owner/repo" from SSH or HTTPS GitHub remote URLs.
func parseNameWithOwner(remoteURL string) string {
	remoteURL = strings.TrimSuffix(remoteURL, ".git")
	if strings.HasPrefix(remoteURL, "git@github.com:") {
		return strings.TrimPrefix(remoteURL, "git@github.com:")
	}
	if idx := strings.Index(remoteURL, "github.com/"); idx >= 0 {
		return remoteURL[idx+len("github.com/"):]
	}
	return ""
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}
