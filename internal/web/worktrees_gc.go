package web

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"symphony/internal/metrics"
	"symphony/internal/sysevent"
	"symphony/internal/worktree"
)

// GCScannerFunc triggers one GC scan. A nil value means the scan endpoint
// returns 200 with triggered=false, indicating the scanner is not available
// in the web process.
type GCScannerFunc func(ctx context.Context) error

// gcStore is the subset of *metrics.Store the WorktreesGCAPI depends on.
type gcStore interface {
	ListGCCandidates(ctx context.Context) ([]metrics.GCCandidate, error)
	ListGCHistoryEvents(ctx context.Context, limit, offset int) ([]metrics.SysEvent, int64, error)
}

// WorktreesGCAPI handles /api/worktrees/gc/* endpoints:
//
//   - GET  /api/worktrees/gc/candidates   — per-worktree GC verdict badges
//   - POST /api/worktrees/gc/scan         — trigger a dry-run GC scan
//   - GET  /api/worktrees/gc/history      — paginated gc_removed/gc_skipped events
//   - POST /api/worktrees/gc/remove-all   — bulk delete GC candidate worktrees
//
// Store may be nil (daemon not yet running); handlers return empty data.
// Scanner may be nil (web process cannot write sys_events); scan returns ok but triggered=false.
// Mode is "dry_run" (default) or "auto_delete".
// WorkspaceDir is required for remove-all; empty WorkspaceDir causes 400 on all paths.
type WorktreesGCAPI struct {
	Store        gcStore
	Scanner      GCScannerFunc
	Mode         string
	WorkspaceDir string
}

func (a *WorktreesGCAPI) register(r *gin.Engine) {
	g := r.Group("/api/worktrees/gc")
	g.GET("/candidates", a.candidates)
	g.POST("/scan", a.scan)
	g.GET("/history", a.history)
	g.POST("/remove-all", a.removeAll)
}

// gcCandidateRow is the JSON shape for one GC candidate entry.
type gcCandidateRow struct {
	Path      string `json:"path"`
	Branch    string `json:"branch"`
	ThreadKey string `json:"thread_key"`
	Badge     string `json:"badge"`  // "safe" | "stale" | "GC候補" | "保護"
	Reason    string `json:"reason"` // human-readable reason for the badge
}

// gcHistoryRow is the JSON shape for one GC history event.
type gcHistoryRow struct {
	Ts           string `json:"ts"`
	Op           string `json:"op"`
	TargetRepo   string `json:"target_repo"`
	TargetNumber *int64 `json:"target_number,omitempty"`
	Attrs        string `json:"attrs"`
}

// candidates handles GET /api/worktrees/gc/candidates.
//
// Badge computation uses only DB state (no GitHub API calls):
//   - Read candidates from bot_issue_worktrees via ListGCCandidates
//   - Read .symphony-meta.json per path to determine created_by
//   - Look up latest GC event per thread from ListGCHistoryEvents
//   - Return badge: safe / stale / GC候補 / 保護
func (a *WorktreesGCAPI) candidates(c *gin.Context) {
	mode := a.gcMode()
	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []gcCandidateRow{}, "mode": mode})
		return
	}
	ctx := c.Request.Context()

	candidates, err := a.Store.ListGCCandidates(ctx)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	// Fetch recent GC events (generous limit to cover all active worktrees).
	events, _, err := a.Store.ListGCHistoryEvents(ctx, 500, 0)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	// Build map (target_repo + "#" + target_number) -> latest event.
	// Events come ordered ts DESC, so the first hit per key is the latest.
	latestByThread := make(map[string]*metrics.SysEvent, len(events))
	for i := range events {
		ev := &events[i]
		if ev.TargetNumber == nil {
			continue
		}
		k := ev.TargetRepo + "#" + strconv.FormatInt(*ev.TargetNumber, 10)
		if _, exists := latestByThread[k]; !exists {
			latestByThread[k] = ev
		}
	}

	out := make([]gcCandidateRow, 0, len(candidates))
	for _, cand := range candidates {
		createdBy := worktree.ReadWorktreeMeta(cand.Path)

		// Look up the latest GC event for this candidate's thread.
		var latest *metrics.SysEvent
		repo, issueN := splitGCThreadKey(cand.ThreadKey)
		if repo != "" {
			latest = latestByThread[repo+"#"+strconv.FormatInt(int64(issueN), 10)]
		}

		badge, reason := gcBadgeFor(createdBy, latest)
		out = append(out, gcCandidateRow{
			Path:      cand.Path,
			Branch:    cand.Branch,
			ThreadKey: cand.ThreadKey,
			Badge:     badge,
			Reason:    reason,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": out, "mode": mode})
}

// scan handles POST /api/worktrees/gc/scan.
// When Scanner is nil (web process), it returns ok=true, triggered=false.
// When Scanner is wired (e.g. in integration tests), it runs the scan.
func (a *WorktreesGCAPI) scan(c *gin.Context) {
	if a.Scanner == nil {
		c.JSON(http.StatusOK, gin.H{
			"ok":        true,
			"triggered": false,
			"message":   "GC scanner is not available from the web process; use the daemon",
		})
		return
	}
	if err := a.Scanner(c.Request.Context()); err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeScanFailed, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "triggered": true})
}

// history handles GET /api/worktrees/gc/history.
// Returns gc_removed and gc_skipped events, newest first, with pagination.
func (a *WorktreesGCAPI) history(c *gin.Context) {
	if a.Store == nil {
		c.JSON(http.StatusOK, gin.H{"data": []gcHistoryRow{}, "total": int64(0)})
		return
	}

	limit := 50
	offset := 0

	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "limit must be a positive integer")
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}
	if v := c.Query("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "offset must be a non-negative integer")
			return
		}
		offset = n
	}

	rows, total, err := a.Store.ListGCHistoryEvents(c.Request.Context(), limit, offset)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeQueryFailed, err.Error())
		return
	}

	out := make([]gcHistoryRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, gcHistoryRow{
			Ts:           r.Ts,
			Op:           r.Op,
			TargetRepo:   r.TargetRepo,
			TargetNumber: r.TargetNumber,
			Attrs:        r.Attrs,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": out, "total": total})
}

// gcMode returns the display mode string.
func (a *WorktreesGCAPI) gcMode() string {
	if a.Mode == "auto_delete" {
		return "auto_delete"
	}
	return "dry_run"
}

// gcBadgeFor returns the GC badge and reason for a worktree candidate.
// createdBy is the value from .symphony-meta.json; latestEvent is the most
// recent gc_removed or gc_skipped event for this candidate's thread (nil if none).
func gcBadgeFor(createdBy string, latestEvent *metrics.SysEvent) (badge, reason string) {
	if createdBy != "daemon" {
		// "manual", "" (no meta file), or unknown values are conservatively protected.
		return "保護", "created_by=" + createdBy
	}
	if latestEvent == nil {
		return "safe", "no_scan"
	}
	if latestEvent.Op == sysevent.OpWorktreeGCRemoved {
		return "GC候補", "removed"
	}
	// gc_skipped: derive badge from the skip reason in attrs JSON.
	skipReason := parseGCSkipReason(latestEvent.Attrs)
	switch skipReason {
	case "dry_run":
		return "GC候補", skipReason
	case "pr_not_merged":
		return "stale", skipReason
	case "manual", "unknown_created_by":
		return "保護", skipReason
	default:
		// "issue_open", API errors, or empty → safe.
		return "safe", skipReason
	}
}

// parseGCSkipReason extracts the "reason" field from a gc_skipped attrs JSON
// string (e.g. `{"reason":"dry_run"}` → "dry_run"). Returns "" on any error.
func parseGCSkipReason(attrs string) string {
	var m struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(attrs), &m); err != nil {
		return ""
	}
	return m.Reason
}

// splitGCThreadKey splits a thread_key like "owner/repo#42" into "owner/repo"
// and 42. Returns ("", 0) when the format is not recognised.
func splitGCThreadKey(threadKey string) (nameWithOwner string, issueNumber int) {
	idx := strings.LastIndex(threadKey, "#")
	if idx < 0 {
		return "", 0
	}
	n, err := strconv.Atoi(threadKey[idx+1:])
	if err != nil || n <= 0 {
		return "", 0
	}
	return threadKey[:idx], n
}

// gcBulkRemoveRequest is the body of POST /api/worktrees/gc/remove-all.
type gcBulkRemoveRequest struct {
	Paths []string `json:"paths"`
}

// gcBulkRemoveRemovedItem is one successfully removed worktree path.
type gcBulkRemoveRemovedItem struct {
	Path string `json:"path"`
}

// gcBulkRemoveFailedItem is one worktree path that could not be removed.
type gcBulkRemoveFailedItem struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// removeAll handles POST /api/worktrees/gc/remove-all.
//
// Only available in auto_delete mode; dry_run returns 409.
// Each path is validated against WorkspaceDir before removal.
// Partial failures are reported in the "failed" array; the handler
// still returns 200 so the caller can inspect which paths succeeded.
func (a *WorktreesGCAPI) removeAll(c *gin.Context) {
	if a.gcMode() != "auto_delete" {
		WriteError(c, http.StatusConflict, ErrCodeAutoDeleteRequired,
			"GC bulk delete requires auto_delete mode; current mode is "+a.gcMode())
		return
	}

	var req gcBulkRemoveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, "paths is required")
		return
	}
	if len(req.Paths) == 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidBody, "paths must be non-empty")
		return
	}

	removed := make([]gcBulkRemoveRemovedItem, 0, len(req.Paths))
	failed := make([]gcBulkRemoveFailedItem, 0)

	for _, p := range req.Paths {
		target, err := filepath.Abs(p)
		if err != nil {
			failed = append(failed, gcBulkRemoveFailedItem{Path: p, Error: err.Error()})
			continue
		}
		if err := assertUnderWorkspace(target, a.WorkspaceDir); err != nil {
			failed = append(failed, gcBulkRemoveFailedItem{Path: p, Error: err.Error()})
			continue
		}
		if err := worktree.Remove(c.Request.Context(), target); err != nil {
			failed = append(failed, gcBulkRemoveFailedItem{Path: p, Error: err.Error()})
			continue
		}
		removed = append(removed, gcBulkRemoveRemovedItem{Path: p})
	}

	c.JSON(http.StatusOK, gin.H{
		"removed": removed,
		"failed":  failed,
	})
}
