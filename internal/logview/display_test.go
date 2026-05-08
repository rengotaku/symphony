package logview

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLines_PlainTextEntries(t *testing.T) {
	lines := []string{
		"[heartbeat] T+5m  modified=2 files",
		"[rate_limit] type=seven_day status=allowed_warning resetsAt=2026-01-01T00:00:00Z waitSec=100",
		"[pattern] 探索ループ検出",
	}
	entries := parseLines(lines)
	if len(entries) != 3 {
		t.Fatalf("want 3 entries, got %d", len(entries))
	}
	if entries[0].kind != "heartbeat" {
		t.Errorf("want heartbeat, got %q", entries[0].kind)
	}
	if strings.Contains(entries[0].content, "[heartbeat]") {
		t.Errorf("content should not repeat the bracket prefix: %q", entries[0].content)
	}
	if entries[1].kind != "rate_limit" {
		t.Errorf("want rate_limit, got %q", entries[1].kind)
	}
	if entries[2].kind != "pattern" {
		t.Errorf("want pattern, got %q", entries[2].kind)
	}
}

func TestParseLines_AssistantToolUse(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"src/main.go"}}]}}`,
	}
	entries := parseLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if entries[0].kind != "tool_use" {
		t.Errorf("want tool_use, got %q", entries[0].kind)
	}
	if !strings.Contains(entries[0].content, "Read") {
		t.Errorf("content should contain tool name: %q", entries[0].content)
	}
}

func TestParseLines_AssistantText(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"テストを書きます"}]}}`,
	}
	entries := parseLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if entries[0].kind != "text" {
		t.Errorf("want text, got %q", entries[0].kind)
	}
	if entries[0].content != "テストを書きます" {
		t.Errorf("unexpected content: %q", entries[0].content)
	}
}

func TestParseLines_SkipsNonJSON(t *testing.T) {
	lines := []string{
		"bwrap: some bwrap startup message",
		"",
	}
	entries := parseLines(lines)
	if len(entries) != 0 {
		t.Errorf("want 0 entries, got %d", len(entries))
	}
}

func TestTail_FormattedOutput(t *testing.T) {
	content := strings.Join([]string{
		"[heartbeat] T+1m  modified=0 files",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]}}`,
		"[heartbeat] T+2m  modified=1 files",
	}, "\n")

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Tail(&buf, path, 10, false); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if !strings.Contains(out, "[heartbeat]") {
		t.Error("output should contain [heartbeat]")
	}
	if !strings.Contains(out, "[text]") {
		t.Error("output should contain [text]")
	}
	if !strings.Contains(out, "hello") {
		t.Error("output should contain text content")
	}
}

func TestTail_RawOutput(t *testing.T) {
	content := "[heartbeat] T+1m  modified=0 files\nsome other line\n"
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Tail(&buf, path, 10, true); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if !strings.Contains(out, "[heartbeat] T+1m  modified=0 files") {
		t.Error("raw output should contain the raw line")
	}
	if !strings.Contains(out, "some other line") {
		t.Error("raw output should contain all lines")
	}
}

func TestTail_TruncatesToN(t *testing.T) {
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, "[heartbeat] T+"+string(rune('0'+i))+"m  modified=0 files")
	}
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Tail(&buf, path, 5, false); err != nil {
		t.Fatal(err)
	}

	got := strings.Count(buf.String(), "[heartbeat]")
	if got != 5 {
		t.Errorf("want 5 heartbeat entries, got %d", got)
	}
}

func TestParseLines_JSONHeartbeat(t *testing.T) {
	lines := []string{
		`{"ts":"2026-05-07T10:00:00Z","kind":"heartbeat","elapsed_min":8,"modified":0,"tools":7,"last_tool":"Read","api":3,"phase":"reading"}`,
	}
	entries := parseLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.kind != "heartbeat" {
		t.Errorf("want kind=heartbeat, got %q", e.kind)
	}
	if !strings.Contains(e.content, "T+8m") {
		t.Errorf("content should contain elapsed_min: %q", e.content)
	}
	if !strings.Contains(e.content, "tools=7") {
		t.Errorf("content should contain tools=7: %q", e.content)
	}
	if !strings.Contains(e.content, "phase=reading") {
		t.Errorf("content should contain phase=reading: %q", e.content)
	}
	if !strings.Contains(e.content, "last=Read") {
		t.Errorf("content should contain last=Read: %q", e.content)
	}
}

func TestParseLines_JSONHeartbeat_NoLastTool(t *testing.T) {
	lines := []string{
		`{"ts":"2026-05-07T10:00:00Z","kind":"heartbeat","elapsed_min":2,"modified":0,"tools":0,"api":0,"phase":"idle"}`,
	}
	entries := parseLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if strings.Contains(entries[0].content, "last=") {
		t.Errorf("content should not contain last= when last_tool is empty: %q", entries[0].content)
	}
	if !strings.Contains(entries[0].content, "phase=idle") {
		t.Errorf("content should contain phase=idle: %q", entries[0].content)
	}
}

func TestParseEventLines_PreToolUse(t *testing.T) {
	lines := []string{
		`{"ts":"2026-05-07T10:00:00Z","hook":"PreToolUse","data":{"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_use_id":"toolu_abc"}}`,
	}
	entries := parseEventLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	e := entries[0]
	if e.kind != "hook" {
		t.Errorf("want kind=hook, got %q", e.kind)
	}
	if !strings.Contains(e.content, "PreToolUse") {
		t.Errorf("content should contain hook name: %q", e.content)
	}
	if !strings.Contains(e.content, "Read") {
		t.Errorf("content should contain tool_name: %q", e.content)
	}
}

func TestParseEventLines_SessionStart(t *testing.T) {
	lines := []string{
		`{"ts":"2026-05-07T10:00:00Z","hook":"SessionStart","data":{"source":"startup","model":"claude-sonnet-4-6"}}`,
	}
	entries := parseEventLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if !strings.Contains(entries[0].content, "source=startup") {
		t.Errorf("content should contain source: %q", entries[0].content)
	}
}

func TestParseEventLines_StopFailure(t *testing.T) {
	lines := []string{
		`{"ts":"2026-05-07T10:00:00Z","hook":"StopFailure","data":{"error":"rate_limit_exceeded"}}`,
	}
	entries := parseEventLines(lines)
	if len(entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(entries))
	}
	if !strings.Contains(entries[0].content, "rate_limit_exceeded") {
		t.Errorf("content should contain error: %q", entries[0].content)
	}
}

func TestParseEventLines_SkipsInvalidLines(t *testing.T) {
	lines := []string{
		"not json",
		`{"hook":""}`,
		`{"ts":"...","hook":"Stop","data":null}`,
	}
	entries := parseEventLines(lines)
	// "Stop" with no extra data is still valid
	if len(entries) != 1 {
		t.Errorf("want 1 valid entry (Stop), got %d", len(entries))
	}
	if entries[0].content != "Stop" {
		t.Errorf("want content=Stop, got %q", entries[0].content)
	}
}

func TestEventsPathFrom(t *testing.T) {
	got := eventsPathFrom("/home/user/.config/symphony/logs/PVTI_abc-1234567890.log")
	want := "/home/user/.config/symphony/logs/PVTI_abc-1234567890-events.jsonl"
	if got != want {
		t.Errorf("eventsPathFrom = %q, want %q", got, want)
	}
}
