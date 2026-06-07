package web

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// journalReader is the interface for reading systemd journal entries for
// symphony-daemon. The concrete implementation shells out to journalctl;
// tests inject a fake.
type journalReader interface {
	// ReadEntries reads journal entries. since and until are RFC3339 strings
	// (empty = no bound). limit caps returned entries.
	// Returns (entries, warning, error). warning is non-empty and error is nil
	// when journalctl is unavailable (non-systemd / CI / Docker).
	ReadEntries(ctx context.Context, since, until string, limit int) ([]JournalEntry, string, error)
}

// JournalEntry is one parsed line from the systemd journal.
type JournalEntry struct {
	Ts       string `json:"ts"`
	Message  string `json:"message"`
	Priority int    `json:"priority"` // 0=emerg..7=debug (syslog)
	PID      string `json:"pid"`
}

// CrashEvent is a crash-related journal entry extracted by the crashes endpoint.
type CrashEvent struct {
	Ts             string `json:"ts"`
	Kind           string `json:"kind"` // see markerKind* constants
	Message        string `json:"message"`
	RestartCounter int    `json:"restart_counter"` // -1 if unknown
}

// JournalSegment is one daemon lifecycle unit (a single start→stop interval).
type JournalSegment struct {
	RestartCounter int      `json:"restart_counter"` // 0 = initial start, N = Nth restart
	StartedAt      string   `json:"started_at"`
	StoppedAt      string   `json:"stopped_at,omitempty"` // empty if daemon still running
	CrashKinds     []string `json:"crash_kinds"`          // distinct marker kinds seen
}

// JournalWindowEntry is one entry in the /api/journal/window response.
type JournalWindowEntry struct {
	Ts            string `json:"ts"`
	Message       string `json:"message"`
	Priority      int    `json:"priority"`
	PID           string `json:"pid"`
	IsCrashMarker bool   `json:"is_crash_marker"`
	MarkerKind    string `json:"marker_kind,omitempty"`
}

// JournalAPI wires the /api/journal/* endpoints.
// Reader may be nil — all handlers return empty data rather than 500 in that case.
type JournalAPI struct {
	Reader journalReader
}

func (a *JournalAPI) register(r *gin.Engine) {
	r.GET("/api/journal/crashes", a.crashes)
	r.GET("/api/journal/window", a.window)
	r.GET("/api/journal/segments", a.segments)
}

const (
	journalMaxEntries    = 2000
	journalDefaultWindow = 5
	journalMaxWindow     = 60
)

// Marker kind constants for CrashEvent.Kind and JournalWindowEntry.MarkerKind.
const (
	markerPanic             = "panic"
	markerGoroutineStack    = "goroutine_stack"
	markerSIGSEGV           = "sigsegv"
	markerSignalKilled      = "signal_killed"
	markerOOM               = "oom"
	markerMainProcessExited = "main_process_exited"
	markerStartLimitHit     = "start_limit_hit"
)

var (
	rePanic             = regexp.MustCompile(`panic:`)
	reGoroutineStack    = regexp.MustCompile(`goroutine \d+ \[`)
	reSIGSEGV           = regexp.MustCompile(`SIGSEGV`)
	reSignalKilled      = regexp.MustCompile(`signal: killed`)
	reOOM               = regexp.MustCompile(`(?i)out of memory`)
	reMainProcessExited = regexp.MustCompile(`Main process exited`)
	reStartLimitHit     = regexp.MustCompile(`start-limit`)
	reRestartCounter    = regexp.MustCompile(`restart counter is at (\d+)`)
	reStarted           = regexp.MustCompile(`^Started `)
	reStopped           = regexp.MustCompile(`^Stopped |^Stopping `)
)

// detectMarkerKind returns the crash marker kind for msg, or "" if not a marker.
func detectMarkerKind(msg string) string {
	switch {
	case rePanic.MatchString(msg):
		return markerPanic
	case reGoroutineStack.MatchString(msg):
		return markerGoroutineStack
	case reSIGSEGV.MatchString(msg):
		return markerSIGSEGV
	case reOOM.MatchString(msg):
		return markerOOM
	case reSignalKilled.MatchString(msg):
		return markerSignalKilled
	case reMainProcessExited.MatchString(msg):
		return markerMainProcessExited
	case reStartLimitHit.MatchString(msg):
		return markerStartLimitHit
	default:
		return ""
	}
}

// crashes handles GET /api/journal/crashes.
// Returns a flat list of crash-related events, newest last.
func (a *JournalAPI) crashes(c *gin.Context) {
	if a.Reader == nil {
		c.JSON(http.StatusOK, gin.H{"data": []CrashEvent{}, "warning": nil})
		return
	}
	entries, warning, err := a.Reader.ReadEntries(c.Request.Context(), "", "", journalMaxEntries)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeJournalReadFailed, err.Error())
		return
	}
	crashes, _ := buildCrashesAndSegments(entries)
	c.JSON(http.StatusOK, gin.H{"data": crashes, "warning": nullableString(warning)})
}

// window handles GET /api/journal/window?around=<RFC3339>&minutes=<N>.
// Returns all entries within ±N minutes of `around`, with crash marker annotations.
func (a *JournalAPI) window(c *gin.Context) {
	if a.Reader == nil {
		c.JSON(http.StatusOK, gin.H{"data": []JournalWindowEntry{}, "warning": nil})
		return
	}
	aroundStr := c.Query("around")
	if aroundStr == "" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "around is required (RFC3339)")
		return
	}
	around, err := time.Parse(time.RFC3339, aroundStr)
	if err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "around must be RFC3339")
		return
	}
	minutes := journalDefaultWindow
	if v := c.Query("minutes"); v != "" {
		n, pErr := strconv.Atoi(v)
		if pErr != nil || n <= 0 {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "minutes must be a positive integer")
			return
		}
		if n > journalMaxWindow {
			n = journalMaxWindow
		}
		minutes = n
	}
	since := around.Add(-time.Duration(minutes) * time.Minute).Format(time.RFC3339)
	until := around.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)

	entries, warning, err := a.Reader.ReadEntries(c.Request.Context(), since, until, journalMaxEntries)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeJournalReadFailed, err.Error())
		return
	}
	out := make([]JournalWindowEntry, 0, len(entries))
	for _, e := range entries {
		kind := detectMarkerKind(e.Message)
		out = append(out, JournalWindowEntry{
			Ts:            e.Ts,
			Message:       e.Message,
			Priority:      e.Priority,
			PID:           e.PID,
			IsCrashMarker: kind != "",
			MarkerKind:    kind,
		})
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "warning": nullableString(warning)})
}

// segments handles GET /api/journal/segments.
// Returns lifecycle segments (one per daemon start→stop interval).
func (a *JournalAPI) segments(c *gin.Context) {
	if a.Reader == nil {
		c.JSON(http.StatusOK, gin.H{"data": []JournalSegment{}, "warning": nil})
		return
	}
	entries, warning, err := a.Reader.ReadEntries(c.Request.Context(), "", "", journalMaxEntries)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeJournalReadFailed, err.Error())
		return
	}
	_, segs := buildCrashesAndSegments(entries)
	c.JSON(http.StatusOK, gin.H{"data": segs, "warning": nullableString(warning)})
}

// buildCrashesAndSegments processes entries (in chronological order) to extract
// crash events and lifecycle segments. Both slices are non-nil on return.
func buildCrashesAndSegments(entries []JournalEntry) ([]CrashEvent, []JournalSegment) {
	crashes := make([]CrashEvent, 0)
	segments := make([]JournalSegment, 0)

	currentCounter := 0
	inSegment := false
	var segStart string
	seenKinds := map[string]struct{}{}

	closeSegment := func(stoppedAt string) {
		if !inSegment {
			return
		}
		kinds := make([]string, 0, len(seenKinds))
		for k := range seenKinds {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		seg := JournalSegment{
			RestartCounter: currentCounter,
			StartedAt:      segStart,
			CrashKinds:     kinds,
		}
		if stoppedAt != "" {
			seg.StoppedAt = stoppedAt
		}
		segments = append(segments, seg)
		inSegment = false
		seenKinds = map[string]struct{}{}
	}

	for _, e := range entries {
		msg := e.Message

		// Update restart counter from systemd restart scheduler messages.
		if m := reRestartCounter.FindStringSubmatch(msg); m != nil {
			if n, convErr := strconv.Atoi(m[1]); convErr == nil {
				currentCounter = n
			}
		}

		// Track segment lifecycle via Started / Stopped systemd control messages.
		if reStarted.MatchString(msg) {
			closeSegment("") // close any previously open segment that had no Stopped event
			inSegment = true
			segStart = e.Ts
		} else if reStopped.MatchString(msg) {
			closeSegment(e.Ts)
		}

		// Detect crash markers.
		if kind := detectMarkerKind(msg); kind != "" {
			crashes = append(crashes, CrashEvent{
				Ts:             e.Ts,
				Kind:           kind,
				Message:        msg,
				RestartCounter: currentCounter,
			})
			seenKinds[kind] = struct{}{}
		}
	}

	// Close an open segment — daemon still running when journal was captured.
	closeSegment("")

	return crashes, segments
}

// nullableString returns nil for empty string, or the string value.
// Used to emit JSON null instead of "" for optional warning fields.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
