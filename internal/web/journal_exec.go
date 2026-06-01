package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// JournalctlReader implements journalReader by shelling out to journalctl.
// A missing or failing journalctl (non-systemd environments, CI, Docker) is
// surfaced as a warning rather than an error so the web UI degrades gracefully.
type JournalctlReader struct {
	// Unit is the systemd unit name. Defaults to "symphony-daemon".
	Unit string
}

func (r *JournalctlReader) unitName() string {
	if r.Unit != "" {
		return r.Unit
	}
	return "symphony-daemon"
}

// ReadEntries runs journalctl and returns parsed entries.
func (r *JournalctlReader) ReadEntries(ctx context.Context, since, until string, limit int) ([]JournalEntry, string, error) {
	args := []string{
		"--user",
		"-u", r.unitName(),
		"-o", "json",
		"--no-pager",
		"-n", strconv.Itoa(limit),
	}
	if since != "" {
		args = append(args, "--since", toJournalctlTime(since))
	}
	if until != "" {
		args = append(args, "--until", toJournalctlTime(until))
	}

	cmd := exec.CommandContext(ctx, "journalctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Non-zero exit: no systemd user session, permission denied, etc.
			warn := strings.TrimSpace(stderr.String())
			if warn == "" {
				warn = "journalctl exited with non-zero status"
			}
			return nil, "journalctl unavailable: " + warn, nil
		}
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			return nil, "journalctl not found (non-systemd environment)", nil
		}
		return nil, "", fmt.Errorf("exec journalctl: %w", err)
	}

	entries, parseErr := parseJournalctlOutput(stdout.Bytes())
	return entries, "", parseErr
}

// toJournalctlTime converts an RFC3339 string to the format journalctl accepts
// for --since / --until: "YYYY-MM-DD HH:MM:SS UTC".
func toJournalctlTime(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return rfc3339
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

// journalRawEntry mirrors the JSON fields emitted by `journalctl -o json`.
type journalRawEntry struct {
	RealtimeTimestamp string          `json:"__REALTIME_TIMESTAMP"` // microseconds since epoch
	Message           json.RawMessage `json:"MESSAGE"`              // string or []byte
	Priority          string          `json:"PRIORITY"`             // "0".."7"
	PID               string          `json:"_PID"`
}

// parseJournalctlOutput parses newline-delimited JSON from journalctl stdout.
// Malformed lines are silently skipped; only a scanner error is propagated.
func parseJournalctlOutput(data []byte) ([]JournalEntry, error) {
	var entries []JournalEntry
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var raw journalRawEntry
		if err := json.Unmarshal(line, &raw); err != nil {
			continue // skip malformed lines
		}
		e := convertJournalEntry(raw)
		entries = append(entries, e)
	}
	return entries, sc.Err()
}

// convertJournalEntry maps a raw journalctl JSON object to a JournalEntry.
func convertJournalEntry(raw journalRawEntry) JournalEntry {
	ts := parseJournalTimestamp(raw.RealtimeTimestamp)
	priority, _ := strconv.Atoi(raw.Priority)
	return JournalEntry{
		Ts:       ts,
		Message:  parseJournalMessage(raw.Message),
		Priority: priority,
		PID:      raw.PID,
	}
}

// parseJournalTimestamp converts journald's microsecond-epoch string to RFC3339Nano.
func parseJournalTimestamp(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	us, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	return time.Unix(us/1_000_000, (us%1_000_000)*1000).UTC().Format(time.RFC3339Nano)
}

// parseJournalMessage decodes a journald MESSAGE field.
// journalctl -o json emits MESSAGE as a JSON string for text, or as an array
// of byte values for binary data. We handle both.
func parseJournalMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var bs []uint8
	if err := json.Unmarshal(raw, &bs); err == nil {
		return string(bs)
	}
	return ""
}
