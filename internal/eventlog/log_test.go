package eventlog

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"symphony/internal/persistlog"
)

func TestLogNilSafety(t *testing.T) {
	var l *Log
	ctx := context.Background()
	if err := l.AppendSysEvent(ctx, SysEventRecord{Op: "x", Phase: "ok"}); err != nil {
		t.Errorf("nil Log.AppendSysEvent should be no-op, got %v", err)
	}
	if err := l.AppendBotEvent(ctx, BotEventRecord{ThreadKey: "a/b#1", Event: "e"}); err != nil {
		t.Errorf("nil Log.AppendBotEvent should be no-op, got %v", err)
	}
	if rows, err := l.ListSysEvents(ctx, SysEventsFilter{}); err != nil || rows != nil {
		t.Errorf("nil Log.ListSysEvents should return nil, got %v %v", rows, err)
	}
	if n, err := l.CountSysEvents(ctx, SysEventsFilter{}); err != nil || n != 0 {
		t.Errorf("nil Log.CountSysEvents should return 0, got %d %v", n, err)
	}
	if rows, err := l.ListBotEvents(ctx, "a/b#1", 0); err != nil || rows != nil {
		t.Errorf("nil Log.ListBotEvents should return nil, got %v %v", rows, err)
	}
	if has, err := l.HasBotEventForThread(ctx, "a/b#1"); err != nil || has {
		t.Errorf("nil Log.HasBotEventForThread should be false, got %v %v", has, err)
	}
	if has, err := l.HasBotEventOfType(ctx, "a/b#1", "x"); err != nil || has {
		t.Errorf("nil Log.HasBotEventOfType should be false, got %v %v", has, err)
	}
}

func TestSysEventsRoundTrip(t *testing.T) {
	root := t.TempDir()
	l, err := NewLog(root)
	if err != nil {
		t.Fatalf("NewLog: %v", err)
	}
	defer func() { _ = l.Close() }()

	ctx := context.Background()
	rows := []SysEventRecord{
		{Ts: "2026-05-26T10:00:00Z", Op: "projects.FetchItems", Phase: "ok", OpID: "a"},
		{Ts: "2026-05-26T11:00:00Z", Op: "issues.PostComment", Phase: "error", Error: "boom", OpID: "b", Level: "ERROR"},
		{Ts: "2026-05-25T09:00:00Z", Op: "projects.FetchItems", Phase: "ok", OpID: "c"},
	}
	for _, r := range rows {
		if err := l.AppendSysEvent(ctx, r); err != nil {
			t.Fatalf("AppendSysEvent: %v", err)
		}
	}
	// Flush is implicit via Close on persistlog.Writer; but persistlog
	// Append already flushes per line, so List should see the rows
	// without a Close cycle.

	got, err := l.ListSysEvents(ctx, SysEventsFilter{})
	if err != nil {
		t.Fatalf("ListSysEvents: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d rows, want 3", len(got))
	}
	// DESC by Ts.
	if got[0].OpID != "b" || got[1].OpID != "a" || got[2].OpID != "c" {
		t.Errorf("unexpected order: %+v", got)
	}

	n, err := l.CountSysEvents(ctx, SysEventsFilter{Op: "projects.FetchItems"})
	if err != nil {
		t.Fatalf("CountSysEvents: %v", err)
	}
	if n != 2 {
		t.Errorf("count = %d, want 2", n)
	}

	filtered, err := l.ListSysEvents(ctx, SysEventsFilter{Op: "projects.FetchItems"})
	if err != nil {
		t.Fatalf("ListSysEvents filter: %v", err)
	}
	if len(filtered) != 2 {
		t.Errorf("filtered len = %d, want 2", len(filtered))
	}
	for _, r := range filtered {
		if r.Op != "projects.FetchItems" {
			t.Errorf("row %+v matched filter incorrectly", r)
		}
	}
}

func TestSysEventsSinceUntil(t *testing.T) {
	root := t.TempDir()
	// Pin the persistlog clock so the on-disk file name matches the
	// hardcoded test dates regardless of when CI runs (listDateFiles
	// prunes by filename date, so a 2026-05-30 wall-clock would route
	// the appends into 2026-05-30.jsonl and miss the Since/Until window).
	fixedTime, _ := time.Parse(time.RFC3339, "2026-05-26T10:00:00Z")
	l, err := NewLog(root, persistlog.WithClock(func() time.Time { return fixedTime }))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, ts := range []string{
		"2026-05-25T09:00:00Z", "2026-05-26T10:00:00Z", "2026-05-27T11:00:00Z",
	} {
		if err := l.AppendSysEvent(ctx, SysEventRecord{Ts: ts, Op: "o", Phase: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.ListSysEvents(ctx, SysEventsFilter{Since: "2026-05-26T00:00:00Z", Until: "2026-05-27T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0].Ts, "2026-05-26") {
		t.Errorf("got %+v, want 1 row dated 2026-05-26", got)
	}
}

func TestBotEventsRoundTrip(t *testing.T) {
	root := t.TempDir()
	fixedTime, _ := time.Parse(time.RFC3339, "2026-05-26T10:00:00Z")
	l, err := NewLog(root, persistlog.WithClock(func() time.Time { return fixedTime }))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk := "rengotaku/symphony#366"
	for _, r := range []BotEventRecord{
		{ThreadKey: tk, Event: "mention.received", At: "2026-05-26T10:00:00Z"},
		{ThreadKey: tk, Event: "status.transition", At: "2026-05-26T11:00:00Z"},
		{ThreadKey: "other/repo#1", Event: "x", At: "2026-05-26T12:00:00Z"},
	} {
		if err := l.AppendBotEvent(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.ListBotEvents(ctx, tk, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d, want 2", len(got))
	}
	// DESC by At.
	if got[0].Event != "status.transition" || got[1].Event != "mention.received" {
		t.Errorf("unexpected order: %+v", got)
	}

	// Per-thread on-disk layout: <root>/bot-events/<sanitized>/YYYY-MM-DD.jsonl
	subDir := filepath.Join(root, CategoryBotEvents, SanitizeThreadKey(tk))
	if _, err := os.Stat(filepath.Join(subDir, "2026-05-26.jsonl")); err != nil {
		t.Errorf("expected per-thread file: %v", err)
	}

	has, err := l.HasBotEventForThread(ctx, tk)
	if err != nil || !has {
		t.Errorf("HasBotEventForThread = %v %v, want true nil", has, err)
	}
	has, err = l.HasBotEventOfType(ctx, tk, "mention.received")
	if err != nil || !has {
		t.Errorf("HasBotEventOfType = %v %v, want true nil", has, err)
	}
	has, err = l.HasBotEventOfType(ctx, tk, "no-such-event")
	if err != nil || has {
		t.Errorf("HasBotEventOfType missing should be false, got %v %v", has, err)
	}

	last, err := l.LastBotEventAt(ctx, tk)
	if err != nil {
		t.Fatal(err)
	}
	if last != "2026-05-26T11:00:00Z" {
		t.Errorf("LastBotEventAt = %q, want 2026-05-26T11:00:00Z", last)
	}
}

func TestBotEventsBodyTruncation(t *testing.T) {
	root := t.TempDir()
	l, _ := NewLog(root)
	ctx := context.Background()
	tk := "owner/repo#1"
	body := strings.Repeat("x", BotEventBodyMaxBytes+200)
	if err := l.AppendBotEvent(ctx, BotEventRecord{ThreadKey: tk, Event: "e", Body: body, At: "2026-05-26T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	got, _ := l.ListBotEvents(ctx, tk, 0)
	if len(got) != 1 {
		t.Fatalf("got %d, want 1", len(got))
	}
	if len(got[0].Body) > BotEventBodyMaxBytes {
		t.Errorf("body not truncated: len=%d max=%d", len(got[0].Body), BotEventBodyMaxBytes)
	}
	if !strings.HasSuffix(got[0].Body, "…") {
		t.Errorf("truncated body missing ellipsis: %q", got[0].Body[len(got[0].Body)-3:])
	}
}

func TestMarkAbandonedSysEvents(t *testing.T) {
	root := t.TempDir()
	l, _ := NewLog(root)
	ctx := context.Background()

	day := time.Now().UTC().Format("2006-01-02")
	if err := l.AppendSysEvent(ctx, SysEventRecord{
		Ts: day + "T10:00:00Z", Op: "x", Phase: "start", OpID: "orphan-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.AppendSysEvent(ctx, SysEventRecord{
		Ts: day + "T10:00:00Z", Op: "x", Phase: "start", OpID: "completed-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.AppendSysEvent(ctx, SysEventRecord{
		Ts: day + "T10:01:00Z", Op: "x", Phase: "ok", OpID: "completed-1",
	}); err != nil {
		t.Fatal(err)
	}
	n, err := l.MarkAbandonedSysEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("MarkAbandonedSysEvents wrote %d, want 1", n)
	}

	// The previously-orphaned op_id should now have a phase=abandoned row.
	rows, _ := l.ListSysEvents(ctx, SysEventsFilter{})
	var abandonedOps []string
	for _, r := range rows {
		if r.Phase == "abandoned" {
			abandonedOps = append(abandonedOps, r.OpID)
		}
	}
	sort.Strings(abandonedOps)
	if len(abandonedOps) != 1 || abandonedOps[0] != "orphan-1" {
		t.Errorf("got abandonedOps=%v, want [orphan-1]", abandonedOps)
	}

	// Idempotency: re-running should not double-count the now-closed orphan.
	n2, _ := l.MarkAbandonedSysEvents(ctx)
	if n2 != 0 {
		t.Errorf("second MarkAbandonedSysEvents = %d, want 0", n2)
	}
}
