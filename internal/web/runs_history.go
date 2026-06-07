package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// #86: history view shows past run logs (`*.log`) collected directly from
// `~/.config/symphony/logs/` (flow) and `<logs>/bot/` (bot) without
// touching metrics.db. Live SSE (`/api/runs`) is unchanged; this is a
// separate read-only enumeration so the two paths can not drift on
// active-window vs. archive semantics.

// historyDefaultLimit / historyMaxLimit cap result size. defaults match
// the issue spec: 50 default, 200 hard cap so a forgotten "limit=" never
// returns the full ~57MB of accumulated logs to the SPA at once.
const (
	historyDefaultLimit = 50
	historyMaxLimit     = 200
)

// historyIDRe restricts history ids to the same conservative subset the
// live API uses for run_id. flow stems are "<item>-<unix>" and bot stems
// are "<owner>_<repo>_<num>-<unix>" — both stay inside [A-Za-z0-9_.-]+.
// `.` is allowed only so a debug stem that includes a dotted version
// could be surfaced; `..` is still rejected by the path-prefix check in
// resolveHistoryLog because filepath.Clean collapses it before the
// prefix compare.
var historyIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// HistoryRun is the JSON shape returned by /api/runs/history.
type HistoryRun struct {
	ID     string `json:"id"`
	ItemID string `json:"item_id"` // decoded itemID without _attempt-N suffix (#121)
	Kind   string `json:"kind"`
	Source string `json:"source"`
	// Attempt is 1-based; 1 for first run, 2+ for retries (#121).
	// Added as an additive field — existing clients that ignore it are unaffected.
	Attempt   int    `json:"attempt"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	LogSize   int64  `json:"log_size_bytes"`
	HasEvents bool   `json:"has_events"`
}

func (a *RunsAPI) registerHistory(r *gin.Engine) {
	g := r.Group("/api/runs/history")
	g.GET("", a.historyList)
	g.GET("/:id/log", a.historyLog)
	g.GET("/:id/events", a.historyEvents)
}

func (a *RunsAPI) historyList(c *gin.Context) {
	q := c.Request.URL.Query()

	kind := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	switch kind {
	case "", "all":
		kind = "all"
	case "flow", "bot":
		// ok
	default:
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "kind must be flow|bot|all")
		return
	}

	groupBy := strings.TrimSpace(q.Get("group_by"))

	repo := strings.TrimSpace(q.Get("repo"))
	search := strings.TrimSpace(q.Get("q"))

	from, err := ParseRFC3339("from", q.Get("from"))
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "from must be RFC3339")
		return
	}
	to, err := ParseRFC3339("to", q.Get("to"))
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "to must be RFC3339")
		return
	}

	limit, err := ParsePositiveInt(q.Get("limit"), historyDefaultLimit, historyMaxLimit)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "limit must be a non-negative integer")
		return
	}
	offset, err := ParsePositiveInt(q.Get("offset"), 0, 0)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "offset must be a non-negative integer")
		return
	}

	all, err := a.scanHistoryRuns()
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeScanFailed, err.Error())
		return
	}

	// Filter. All filters AND together; empty filter is a no-op.
	filtered := make([]HistoryRun, 0, len(all))
	for _, run := range all {
		if kind != "all" && run.Kind != kind {
			continue
		}
		if repo != "" && !strings.Contains(run.Source, repo) {
			continue
		}
		if search != "" && !strings.Contains(run.ID, search) && !strings.Contains(run.Source, search) {
			continue
		}
		if from != "" && run.StartedAt != "" && run.StartedAt < from {
			continue
		}
		if to != "" && run.StartedAt != "" && run.StartedAt >= to {
			continue
		}
		filtered = append(filtered, run)
	}

	// group_by=item re-sorts the filtered slice so rows with the same itemID
	// are clustered together (itemID ASC, startedAt DESC). The default sort
	// (newest first globally) is preserved when group_by is absent so existing
	// clients (dashboards, curl) are unaffected.
	if groupBy == "item" {
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].ItemID != filtered[j].ItemID {
				return filtered[i].ItemID < filtered[j].ItemID
			}
			return filtered[i].StartedAt > filtered[j].StartedAt
		})
	}

	total := len(filtered)
	if offset >= total {
		c.JSON(http.StatusOK, gin.H{"data": []HistoryRun{}, "meta": gin.H{"total": total, "limit": limit, "offset": offset}})
		return
	}
	end := offset + limit
	if end > total {
		end = total
	}
	c.JSON(http.StatusOK, gin.H{"data": filtered[offset:end], "meta": gin.H{"total": total, "limit": limit, "offset": offset}})
}

// scanHistoryRuns enumerates `<LogsDir>/*.log` (flow) and
// `<LogsDir>/bot/*.log` (bot). Sibling files (-proxy.log,
// -events.jsonl, -debug.txt, -stop-attempts.txt) are skipped: the
// primary entry is the claude stdout log; events are surfaced via a
// separate endpoint.
func (a *RunsAPI) scanHistoryRuns() ([]HistoryRun, error) {
	if a.LogsDir == "" {
		return []HistoryRun{}, nil
	}
	runs := make([]HistoryRun, 0, 64)

	if more, err := scanHistoryDir(a.LogsDir, "flow"); err != nil {
		return nil, err
	} else {
		runs = append(runs, more...)
	}

	botDir := filepath.Join(a.LogsDir, "bot")
	if more, err := scanHistoryDir(botDir, "bot"); err != nil {
		return nil, err
	} else {
		runs = append(runs, more...)
	}

	// Enrich flow run sources with worktree basenames looked up from metrics DB.
	// Best-effort: any lookup error leaves sources at their stem fallback.
	if a.Metrics != nil {
		flowStems := make([]string, 0, len(runs))
		for _, run := range runs {
			if run.Kind == "flow" {
				flowStems = append(flowStems, run.ItemID)
			}
		}
		if len(flowStems) > 0 {
			if paths, err := a.Metrics.BulkLookupWorktreePaths(context.Background(), flowStems); err == nil {
				for i, run := range runs {
					if run.Kind == "flow" {
						if p := paths[run.ItemID]; p != "" {
							runs[i].Source = sourceFromID(run.ID, run.Kind, p)
						}
					}
				}
			}
		}
	}

	sort.Slice(runs, func(i, j int) bool {
		// Newest first by EndedAt (= log file mtime). Mirrors the Issues
		// list "最終アクション順" change (#171): a long-running flow that
		// keeps appending to its log file should bubble up above runs
		// that started later but have not produced new output. EndedAt
		// is always set in scanHistoryDir from FileInfo.ModTime() so the
		// primary key is never empty; StartedAt then ID act as
		// deterministic tiebreakers.
		if runs[i].EndedAt != runs[j].EndedAt {
			return runs[i].EndedAt > runs[j].EndedAt
		}
		if runs[i].StartedAt != runs[j].StartedAt {
			return runs[i].StartedAt > runs[j].StartedAt
		}
		return runs[i].ID > runs[j].ID
	})
	return runs, nil
}

// scanHistoryDir reads one logs directory and returns one entry per
// non-sibling `.log` file. Missing dir is not an error (the daemon has
// not produced runs yet); we yield zero entries.
func scanHistoryDir(dir, kind string) ([]HistoryRun, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]HistoryRun, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		// Exclude proxy / debug siblings; the claude stdout `.log` is
		// the only first-class entry per #86 "やってはいけないこと".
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
		eventsPath := filepath.Join(dir, id+"-events.jsonl")
		hasEvents := false
		if st, err := os.Stat(eventsPath); err == nil && st.Size() > 0 {
			hasEvents = true
		}
		itemID, attempt := parseRunID(id)
		out = append(out, HistoryRun{
			ID:        id,
			ItemID:    itemID,
			Kind:      kind,
			Source:    sourceFromID(id, kind, ""),
			StartedAt: startedAtFromRunID(id),
			EndedAt:   info.ModTime().UTC().Format(time.RFC3339),
			LogSize:   info.Size(),
			HasEvents: hasEvents,
			Attempt:   attempt,
		})
	}
	return out, nil
}

// worktreeBasename returns the last path segment of p for compact display,
// matching the frontend worktreeLabel behaviour (MetricsTable.tsx:32-38).
// Handles Unix and Windows separators; empty or separator-only input returns "".
func worktreeBasename(p string) string {
	p = strings.TrimRight(p, "/\\")
	if p == "" {
		return ""
	}
	if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// sourceFromID turns "<owner>_<repo>_<num>-<unix>" or "<item>-<unix>"
// into a display string.
//   - flow + non-empty worktreePath → worktree basename (human-readable)
//   - flow + empty worktreePath    → raw item_id stem (fallback)
//   - bot                          → owner/repo#num when parseable, else stem
func sourceFromID(id, kind, worktreePath string) string {
	stem := itemIDFromRunID(id)
	if kind != "bot" {
		if wt := worktreeBasename(worktreePath); wt != "" {
			return wt
		}
		return stem
	}
	// bot stem: owner_repo_num
	last := strings.LastIndex(stem, "_")
	if last <= 0 {
		return stem
	}
	num := stem[last+1:]
	if !allDigits(num) {
		return stem
	}
	rest := stem[:last]
	mid := strings.Index(rest, "_")
	if mid <= 0 {
		return stem
	}
	owner := rest[:mid]
	repo := rest[mid+1:]
	return fmt.Sprintf("%s/%s#%s", owner, repo, num)
}

// resolveHistoryLog returns (path, kind, error). path is guaranteed
// to live under a.LogsDir after filepath.Clean — path-traversal
// attempts are rejected.
func (a *RunsAPI) resolveHistoryLog(id, suffix string) (path, kind string, err error) {
	if !historyIDRe.MatchString(id) {
		return "", "", errors.New("id has forbidden characters")
	}
	cleanID := filepath.Clean(id)
	if cleanID != id || strings.Contains(cleanID, string(filepath.Separator)) {
		return "", "", errors.New("id must not contain path separators")
	}
	// Try flow location first, fall back to bot/.
	flowPath := filepath.Join(a.LogsDir, cleanID+suffix)
	if _, err := os.Stat(flowPath); err == nil {
		if !isWithinDirOrSame(flowPath, a.LogsDir) {
			return "", "", errors.New("resolved path escapes logs dir")
		}
		return flowPath, "flow", nil
	}
	botPath := filepath.Join(a.LogsDir, "bot", cleanID+suffix)
	if _, err := os.Stat(botPath); err == nil {
		if !isWithinDirOrSame(botPath, a.LogsDir) {
			return "", "", errors.New("resolved path escapes logs dir")
		}
		return botPath, "bot", nil
	}
	return "", "", os.ErrNotExist
}

func isWithinDirOrSame(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return !strings.HasPrefix(rel, "..")
}

// historyLog serves the full claude stdout log as text/plain. Supports
// `Range: bytes=` for the "tail of a huge log" case so the SPA does
// not have to slurp a multi-MB body when only the last 64 KiB matters.
func (a *RunsAPI) historyLog(c *gin.Context) {
	id := c.Param("id")
	path, _, err := a.resolveHistoryLog(id, ".log")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			WriteError(c, http.StatusNotFound, ErrCodeNotFound, "run log not found")
			return
		}
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, err.Error())
		return
	}
	serveHistoryFile(c, path, "text/plain; charset=utf-8")
}

// historyEvents serves the JSON-Lines hook events log with secrets
// masked (#86 comment thread: ghs_* / ghp_* / Bearer xxx). The file is
// JSON Lines so it stays plain text on the wire; the SPA parses it
// client-side just like the live log viewer.
func (a *RunsAPI) historyEvents(c *gin.Context) {
	id := c.Param("id")
	path, _, err := a.resolveHistoryLog(id, "-events.jsonl")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			WriteError(c, http.StatusNotFound, ErrCodeNotFound, "events log not found")
			return
		}
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, err.Error())
		return
	}
	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Header("Cache-Control", "no-cache")

	f, err := os.Open(path)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 64*1024)
	bw := bufio.NewWriter(c.Writer)
	defer func() { _ = bw.Flush() }()

	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if _, werr := bw.WriteString(maskSecrets(line)); werr != nil {
				return
			}
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			return
		}
	}
}

// serveHistoryFile writes the file as plain text with Range support.
// The full-file path is the common case (curl --silent); Range is the
// "tail this big log in the SPA" path. We deliberately do not stream
// SSE here — past runs are static, append is impossible.
func serveHistoryFile(c *gin.Context, path, contentType string) {
	f, err := os.Open(path)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	size := info.Size()

	c.Header("Content-Type", contentType)
	c.Header("Accept-Ranges", "bytes")
	c.Header("Cache-Control", "no-cache")

	rangeHeader := c.GetHeader("Range")
	if rangeHeader == "" {
		c.Header("Content-Length", strconv.FormatInt(size, 10))
		c.Status(http.StatusOK)
		_, _ = io.Copy(c.Writer, f)
		return
	}

	start, end, err := parseByteRange(rangeHeader, size)
	if err != nil {
		c.Header("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
		WriteError(c, http.StatusRequestedRangeNotSatisfiable, "INVALID_RANGE", err.Error())
		return
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	length := end - start + 1
	c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	c.Header("Content-Length", strconv.FormatInt(length, 10))
	c.Status(http.StatusPartialContent)
	_, _ = io.CopyN(c.Writer, f, length)
}

// parseByteRange handles the two forms of `Range: bytes=` the SPA
// uses: `bytes=START-END` (explicit slice) and `bytes=-N` (last N
// bytes — the "tail" case that #86 calls out for huge logs). Other
// forms (multi-range, suffix without leading `-`) are rejected as
// 416 since we do not need them yet.
func parseByteRange(header string, size int64) (start, end int64, err error) {
	const prefix = "bytes="
	if !strings.HasPrefix(header, prefix) {
		return 0, 0, errors.New("range must start with bytes=")
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if strings.Contains(spec, ",") {
		return 0, 0, errors.New("multi-range not supported")
	}
	dash := strings.Index(spec, "-")
	if dash < 0 {
		return 0, 0, errors.New("range must contain '-'")
	}
	startStr := strings.TrimSpace(spec[:dash])
	endStr := strings.TrimSpace(spec[dash+1:])
	if size <= 0 {
		return 0, 0, errors.New("file is empty")
	}

	// Suffix form: bytes=-N → last N bytes.
	if startStr == "" {
		if endStr == "" {
			return 0, 0, errors.New("empty range")
		}
		n, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, errors.New("invalid suffix length")
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, nil
	}

	start, err = strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, errors.New("invalid start")
	}
	end = size - 1
	if endStr != "" {
		v, parseErr := strconv.ParseInt(endStr, 10, 64)
		if parseErr != nil || v < start {
			return 0, 0, errors.New("invalid end")
		}
		if v < size {
			end = v
		}
	}
	return start, end, nil
}

// secretsPatterns are sourced from the issue thread: GitHub App
// installation tokens (`ghs_…`), classic PATs (`ghp_…`), and bearer
// headers used in API calls. These are the strings that the bot's
// sandbox is most likely to leak into hook events through Bash
// tool_input / tool_response. The masking is best-effort — if a token
// shape lands in a structurally different place (e.g. JSON-escaped) it
// may slip through; we mask the common cases and defer "exhaustive
// scrub" to a follow-up if it turns out to matter.
var secretsPatterns = []*regexp.Regexp{
	regexp.MustCompile(`gh[oprsu]_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._\-]+`),
}

// maskSecrets returns line with any matched secret pattern replaced by
// "***REDACTED***". Operates on the raw line including the trailing
// newline so we do not strip the JSONL line separator.
func maskSecrets(line string) string {
	for _, re := range secretsPatterns {
		line = re.ReplaceAllString(line, "***REDACTED***")
	}
	return line
}
