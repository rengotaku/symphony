package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const itemHistoryHardCap = 100

// ItemHistoryEntry is one row in GET /api/metrics/:item_id/history response.
type ItemHistoryEntry struct {
	Kind        string `json:"kind"` // "impl" or "qa"
	RunID       string `json:"run_id"`
	StartedAt   string `json:"started_at"`
	EndedAt     string `json:"ended_at"`
	Status      string `json:"status"`
	Cause       string `json:"cause"`
	DurationSec int64  `json:"duration_sec"`
	Attempt     int    `json:"attempt"`
	Source      string `json:"source"`
}

// threadKeyFromIssueURL converts a GitHub issue URL to the bot_threads primary
// key format. "https://github.com/owner/repo/issues/N" → "owner_repo_N".
// Returns "" when the URL does not match the expected format.
func threadKeyFromIssueURL(issueURL string) string {
	const prefix = "https://github.com/"
	if !strings.HasPrefix(issueURL, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(issueURL, prefix)
	// expected segments: owner / repo / "issues" / N
	parts := strings.SplitN(rest, "/", 5)
	if len(parts) < 4 || parts[2] != "issues" {
		return ""
	}
	owner, repo, num := parts[0], parts[1], parts[3]
	if owner == "" || repo == "" || !allDigits(num) {
		return ""
	}
	return owner + "_" + repo + "_" + num
}

// implRunID reconstructs the log-file stem for an impl run stored in the DB.
// The proxy writes "<MakeRunID(itemID,attempt)>-<unix>" as the stem, so we
// can reverse it from the RFC3339 started_at field.
func implRunID(itemID string, attempt int, startedAt string) string {
	var unix int64
	if t, err := time.Parse(time.RFC3339, startedAt); err == nil {
		unix = t.Unix()
	}
	return MakeRunID(itemID, attempt) + "-" + strconv.FormatInt(unix, 10)
}

// scanBotRunsForThread returns HistoryRun entries from <logsDir>/bot/ whose
// filename starts with threadKey-. Mirrors scanHistoryDir but filters by prefix
// so we only surface runs for the relevant issue.
func scanBotRunsForThread(logsDir, threadKey string) ([]HistoryRun, error) {
	botDir := filepath.Join(logsDir, "bot")
	entries, err := os.ReadDir(botDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	prefix := threadKey + "-"
	out := make([]HistoryRun, 0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".log") {
			continue
		}
		// Skip proxy/debug siblings — the primary entry is the claude stdout log.
		if strings.HasSuffix(name, "-proxy.log") || strings.HasSuffix(name, "-debug.log") {
			continue
		}
		id := strings.TrimSuffix(name, ".log")
		if !historyIDRe.MatchString(id) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		_, attempt := parseRunID(id)
		out = append(out, HistoryRun{
			ID:        id,
			Kind:      "bot",
			Source:    sourceFromID(id, "bot", ""),
			StartedAt: startedAtFromRunID(id),
			EndedAt:   info.ModTime().UTC().Format(time.RFC3339),
			LogSize:   info.Size(),
			Attempt:   attempt,
		})
	}
	return out, nil
}

// itemHistory serves GET /api/metrics/:item_id/history.
//
// Returns impl runs (from metrics DB, skipping the most-recent header-card row)
// and QA bot runs (from log files) merged and sorted by started_at DESC.
// itemId not found → 200 + empty data (not 404) so the UI shows "No past runs".
func (a *MetricsAPI) itemHistory(c *gin.Context) {
	itemID := c.Param("item_id")
	if itemID == "" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "item_id is required")
		return
	}

	empty := func() {
		c.JSON(http.StatusOK, gin.H{
			"data": []ItemHistoryEntry{},
			"meta": gin.H{"impl_count": 0, "qa_count": 0, "truncated": false},
		})
	}

	if a.Store == nil {
		empty()
		return
	}

	ctx := c.Request.Context()

	// Fetch up to hardCap+2 rows so we can:
	//   [0]       → header-card row (skipped)
	//   [1..cap]  → past runs to display
	//   [cap+1]   → truncation sentinel (if present, cap was exceeded)
	allImplRows, err := a.Store.ListMetricsByItem(ctx, itemID, itemHistoryHardCap+2)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	if len(allImplRows) == 0 {
		empty()
		return
	}

	issueURL := allImplRows[0].IssueURL

	// Skip row 0 (most-recent → shown in header card).
	historyRows := allImplRows[1:]
	truncated := false
	if len(historyRows) > itemHistoryHardCap {
		historyRows = historyRows[:itemHistoryHardCap]
		truncated = true
	}

	entries := make([]ItemHistoryEntry, 0, len(historyRows))
	for _, row := range historyRows {
		src := worktreeBasename(row.WorktreePath)
		if src == "" {
			src = itemID
		}
		entries = append(entries, ItemHistoryEntry{
			Kind:        "impl",
			RunID:       implRunID(itemID, row.Attempt, row.StartedAt),
			StartedAt:   row.StartedAt,
			EndedAt:     row.FinishedAt,
			Status:      row.Status,
			Cause:       row.Cause,
			DurationSec: row.DurationSec,
			Attempt:     row.Attempt,
			Source:      src,
		})
	}

	// QA runs from log files, keyed by the issue_url → thread_key derivation.
	qaEntries := make([]ItemHistoryEntry, 0)
	if issueURL != "" && a.LogsDir != "" {
		if threadKey := threadKeyFromIssueURL(issueURL); threadKey != "" {
			if botRuns, scanErr := scanBotRunsForThread(a.LogsDir, threadKey); scanErr == nil {
				for _, run := range botRuns {
					qaEntries = append(qaEntries, ItemHistoryEntry{
						Kind:        "qa",
						RunID:       run.ID,
						StartedAt:   run.StartedAt,
						EndedAt:     run.EndedAt,
						Status:      "log only", // Case C: timing from filesystem, not DB
						DurationSec: 0,
						Attempt:     run.Attempt,
						Source:      run.Source,
					})
				}
			}
		}
	}

	implCount := len(entries)
	entries = append(entries, qaEntries...)
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].StartedAt != entries[j].StartedAt {
			return entries[i].StartedAt > entries[j].StartedAt
		}
		return entries[i].RunID > entries[j].RunID
	})

	c.JSON(http.StatusOK, gin.H{
		"data": entries,
		"meta": gin.H{
			"impl_count": implCount,
			"qa_count":   len(qaEntries),
			"truncated":  truncated,
		},
	})
}
