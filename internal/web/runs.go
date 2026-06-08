package web

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"symphony/internal/logview"
	"symphony/internal/metrics"
)

// RunsAPI wires the `/api/runs*` endpoints. Both directories may be missing
// at startup — the daemon creates them lazily — so handlers treat absent
// paths as "no runs yet" (DoD: `/api/runs` returns an empty array) rather
// than 500.
type RunsAPI struct {
	// RunDir is ~/.config/symphony/run/. Each active run leaves a
	// <run_id>.conf file there (written by internal/proxy.Manager); the
	// stem is the run_id this API uses.
	RunDir string
	// LogsDir is ~/.config/symphony/logs/. Live JSON Lines logs live at
	// <LogsDir>/<run_id>.log with a sibling <run_id>-events.jsonl.
	LogsDir string
	// ActiveWindow defines how recent a log file's mtime must be for the
	// run to be considered "active". Zero falls back to defaultActiveWindow
	// (deliberately generous vs. the default 30s heartbeat to absorb
	// hand-stop jitter).
	ActiveWindow time.Duration
	// Now is the clock used to compute staleness. Tests substitute a
	// fixed time so the active-window assertion is deterministic.
	Now func() time.Time
	// SSEKeepAlive controls how often the live-log handler emits an SSE
	// comment line so proxies/browsers do not time the connection out.
	// Zero falls back to defaultKeepAlive.
	SSEKeepAlive time.Duration
	// Metrics is the read-only metrics store used to look up worktree_path for
	// flow runs in /api/runs/history. May be nil — scanning still works but
	// flow sources fall back to the raw item_id stem.
	Metrics *metrics.Store
}

const (
	defaultActiveWindow = 2 * time.Minute
	defaultKeepAlive    = 15 * time.Second
	maxSinceLines       = 500
)

// runIDRe restricts run_id to the conservative subset GitHub item-ids and
// unix timestamps share. The proxy writes "<item>-<unix>" stems, so this
// must accept letters, digits, underscore, and a single hyphen separator;
// it rejects path separators and dotfile traversal.
var runIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// attemptSuffixRe matches the `_attempt-N` portion at the end of a run-ID
// base (after the trailing -<unix> timestamp has been stripped). The `$`
// anchor prevents false-positive matches when the repo/branch name itself
// contains the word "attempt".
var attemptSuffixRe = regexp.MustCompile(`_attempt-(\d+)$`)

// MakeRunID returns the log-file stem for a given itemID and attempt number.
// attempt <= 1 returns itemID unchanged (backward compatible with legacy logs).
// attempt >= 2 appends "_attempt-N" so retried runs are distinguishable.
func MakeRunID(itemID string, attempt int) string {
	if attempt <= 1 {
		return itemID
	}
	return itemID + "_attempt-" + strconv.Itoa(attempt)
}

// parseRunID extracts the itemID and attempt number from a full run-ID
// (which includes the trailing -<unix> timestamp segment). Extraction is
// two-stage so the attempt suffix and the timestamp are always peeled in
// the correct order:
//  1. Strip the trailing -<unix> timestamp to isolate the "base" portion.
//  2. If the base ends with _attempt-N, strip it and return (itemID, N).
//     If no suffix is found, return (base, 1) — the legacy / first-run case.
func parseRunID(runID string) (itemID string, attempt int) {
	base := runID
	idx := strings.LastIndex(runID, "-")
	if idx > 0 && allDigits(runID[idx+1:]) {
		base = runID[:idx]
	}
	if m := attemptSuffixRe.FindStringSubmatch(base); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil && n >= 1 {
			return base[:len(base)-len(m[0])], n
		}
	}
	return base, 1
}

func (a *RunsAPI) register(r *gin.Engine) {
	g := r.Group("/api/runs")
	g.GET("", a.list)
	g.GET("/:run_id/log", a.logStream)
	g.GET("/:run_id/heartbeat", a.heartbeat)
	g.GET("/:run_id/input", a.input)

	// /api/runs/history* lives under the same RunsAPI so it shares the
	// LogsDir resolution and clock. Defined in runs_history.go (#86).
	a.registerHistory(r)
}

// ActiveRun is the JSON shape returned by GET /api/runs.
type ActiveRun struct {
	RunID  string `json:"run_id"`
	ItemID string `json:"item_id"`
	// Kind is "flow" (coding daemon) or "bot" (@symphony Q&A). Defaults
	// to "flow" when the sidecar is missing or has no kind, so legacy
	// runs from pre-#74 deployments stay correctly labelled.
	Kind          string `json:"kind"`
	StartedAt     string `json:"started_at"`
	LogFile       string `json:"log_file"`
	LogModifiedAt string `json:"log_modified_at"`
	// Attempt is 1-based; 1 for the first run, 2+ for retries (#121).
	Attempt int `json:"attempt"`
}

// runSidecar mirrors internal/proxy/manager.go's runSidecar. Duplicated
// (rather than imported) to keep the web package free of a runtime
// dependency on the proxy package and to let the schemas evolve
// independently — sidecars are a stable on-disk contract.
type runSidecar struct {
	Kind    string `json:"kind,omitempty"`
	LogPath string `json:"log_path,omitempty"`
	Input   string `json:"input,omitempty"`
}

// readRunSidecar returns the parsed <stem>.run.json next to a .conf and a
// flag indicating whether the file existed. A missing sidecar is the
// legacy case (pre-#74); callers fall back to LogsDir/<run_id>.log with
// kind="flow". A malformed sidecar is treated the same as missing so a
// corrupt file does not blank the Active Runs list.
func readRunSidecar(runDir, runID string) (runSidecar, bool) {
	body, err := os.ReadFile(filepath.Join(runDir, runID+".run.json"))
	if err != nil {
		return runSidecar{}, false
	}
	var sc runSidecar
	if err := json.Unmarshal(body, &sc); err != nil {
		return runSidecar{}, false
	}
	return sc, true
}

// resolveRunLog returns the run's log path and kind by reading the
// sidecar; missing sidecar means "flow" + LogsDir/<run_id>.log (the
// pre-#74 layout). Centralised here so scanActiveRuns, logStream, and
// heartbeat agree on the lookup.
func (a *RunsAPI) resolveRunLog(runID string) (logPath, kind string) {
	if sc, ok := readRunSidecar(a.RunDir, runID); ok {
		kind = sc.Kind
		if kind == "" {
			kind = "flow"
		}
		if sc.LogPath != "" {
			return sc.LogPath, kind
		}
	} else {
		kind = "flow"
	}
	return filepath.Join(a.LogsDir, runID+".log"), kind
}

func (a *RunsAPI) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *RunsAPI) activeWindow() time.Duration {
	if a.ActiveWindow > 0 {
		return a.ActiveWindow
	}
	return defaultActiveWindow
}

func (a *RunsAPI) list(c *gin.Context) {
	runs, err := a.scanActiveRuns()
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeScanFailed, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": runs})
}

// scanActiveRuns walks RunDir, joins each <run_id>.conf with its log file
// in LogsDir, and keeps only entries whose log mtime is within
// ActiveWindow of Now. Missing directories are not an error (the daemon
// has not run yet); they yield an empty list.
func (a *RunsAPI) scanActiveRuns() ([]ActiveRun, error) {
	if a.RunDir == "" {
		return []ActiveRun{}, nil
	}
	entries, err := os.ReadDir(a.RunDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []ActiveRun{}, nil
		}
		return nil, err
	}

	cutoff := a.now().Add(-a.activeWindow())
	runs := make([]ActiveRun, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".conf") {
			continue
		}
		runID := strings.TrimSuffix(name, ".conf")
		if _, dup := seen[runID]; dup {
			continue
		}
		if !runIDRe.MatchString(runID) {
			continue
		}
		logPath, kind := a.resolveRunLog(runID)
		st, err := os.Stat(logPath)
		if err != nil {
			continue
		}
		if st.ModTime().Before(cutoff) {
			continue
		}
		itemID, attempt := parseRunID(runID)
		seen[runID] = struct{}{}
		runs = append(runs, ActiveRun{
			RunID:         runID,
			ItemID:        itemID,
			Kind:          kind,
			StartedAt:     startedAtFromRunID(runID),
			LogFile:       logPath,
			LogModifiedAt: st.ModTime().UTC().Format(time.RFC3339),
			Attempt:       attempt,
		})
	}

	sort.Slice(runs, func(i, j int) bool {
		return runs[i].LogModifiedAt > runs[j].LogModifiedAt
	})
	return runs, nil
}

// itemIDFromRunID strips the trailing "-<unix-timestamp>" and "_attempt-N"
// segments off a run_id so callers can group multiple runs of the same item.
func itemIDFromRunID(runID string) string {
	id, _ := parseRunID(runID)
	return id
}

// startedAtFromRunID returns the RFC3339 form of the trailing unix
// timestamp segment, or "" if the run_id has no parseable timestamp.
func startedAtFromRunID(runID string) string {
	idx := strings.LastIndex(runID, "-")
	if idx <= 0 || !allDigits(runID[idx+1:]) {
		return ""
	}
	sec, err := strconv.ParseInt(runID[idx+1:], 10, 64)
	if err != nil {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// logStream is the SSE endpoint required by #8 DoD. It maps each new JSON
// Lines log entry to a single `data:` SSE frame. The handler returns when
// the client disconnects (gin propagates the cancellation through
// c.Request.Context()), which terminates the goroutine spawned by
// FollowLines and prevents the goroutine leak called out in #8 DoD.
func (a *RunsAPI) logStream(c *gin.Context) {
	runID := c.Param("run_id")
	if !runIDRe.MatchString(runID) {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "run_id must match [A-Za-z0-9_-]+")
		return
	}
	logPath, _ := a.resolveRunLog(runID)
	if _, err := os.Stat(logPath); err != nil {
		WriteError(c, http.StatusNotFound, ErrCodeNotFound, "run log not found")
		return
	}

	since, err := ParsePositiveInt(c.Query("since"), 0, maxSinceLines)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "since must be a non-negative integer")
		return
	}

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		WriteError(c, http.StatusInternalServerError, ErrCodeNoFlusher, "response writer does not support flushing")
		return
	}

	// Clear the per-connection write deadline so the long-lived SSE
	// stream isn't force-closed by the server-wide cfg.WriteTimeout.
	// Best-effort: not all ResponseWriters expose the deadline (e.g.
	// httptest.ResponseRecorder).
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	// X-Accel-Buffering disables nginx response buffering when symphony
	// sits behind a reverse proxy. Same-origin localhost setups (the only
	// supported topology — see #6) ignore it harmlessly.
	h.Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx := c.Request.Context()
	lines := logview.FollowLines(ctx, logPath, since)

	keepAlive := a.SSEKeepAlive
	if keepAlive <= 0 {
		keepAlive = defaultKeepAlive
	}
	ticker := time.NewTicker(keepAlive)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			envelope, _ := json.Marshal(map[string]string{
				"received_at": time.Now().UTC().Format(time.RFC3339),
				"line":        line,
			})
			if _, err := c.Writer.WriteString("data: " + string(envelope) + "\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := c.Writer.WriteString(": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// Heartbeat is the JSON shape returned by GET /api/runs/:run_id/heartbeat.
// Mirrors the on-disk heartbeatEvent record (internal/runner) but with
// snake_case keys consistent with the rest of the web API.
type Heartbeat struct {
	Ts         string `json:"ts"`
	ElapsedMin int    `json:"elapsed_min"`
	Modified   int    `json:"modified"`
	Tools      int    `json:"tools"`
	LastTool   string `json:"last_tool,omitempty"`
	API        int    `json:"api"`
	Phase      string `json:"phase"`
}

func (a *RunsAPI) heartbeat(c *gin.Context) {
	runID := c.Param("run_id")
	if !runIDRe.MatchString(runID) {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "run_id must match [A-Za-z0-9_-]+")
		return
	}
	logPath, _ := a.resolveRunLog(runID)
	hb, err := latestHeartbeat(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			WriteError(c, http.StatusNotFound, ErrCodeNotFound, "run log not found")
			return
		}
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	if hb == nil {
		WriteError(c, http.StatusNotFound, ErrCodeNotFound, "no heartbeat recorded yet")
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": hb})
}

// input is GET /api/runs/:run_id/input. Returns the full prompt text
// recorded in the run's sidecar file (#703). Returns 404 when the sidecar
// is absent or contains no input field (legacy runs pre-#703).
func (a *RunsAPI) input(c *gin.Context) {
	runID := c.Param("run_id")
	if !runIDRe.MatchString(runID) {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "run_id must match [A-Za-z0-9_-]+")
		return
	}
	sc, ok := readRunSidecar(a.RunDir, runID)
	if !ok || sc.Input == "" {
		WriteError(c, http.StatusNotFound, ErrCodeNotFound, "no input recorded for this run")
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"input": sc.Input}})
}

// latestHeartbeat scans logPath for the most recent JSON object with
// "kind":"heartbeat" and returns it parsed. Returns (nil, nil) when the
// file exists but contains no heartbeat lines yet — distinct from the
// not-exist case so the handler can return 404 with a precise message.
func latestHeartbeat(logPath string) (*Heartbeat, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)

	type wire struct {
		Ts         string `json:"ts"`
		Kind       string `json:"kind"`
		ElapsedMin int    `json:"elapsed_min"`
		Modified   int    `json:"modified"`
		Tools      int    `json:"tools"`
		LastTool   string `json:"last_tool"`
		API        int    `json:"api"`
		Phase      string `json:"phase"`
	}
	var last *Heartbeat
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var w wire
		if err := json.Unmarshal(line, &w); err != nil {
			continue
		}
		if w.Kind != "heartbeat" {
			continue
		}
		last = &Heartbeat{
			Ts: w.Ts, ElapsedMin: w.ElapsedMin, Modified: w.Modified,
			Tools: w.Tools, LastTool: w.LastTool, API: w.API, Phase: w.Phase,
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return last, nil
}
