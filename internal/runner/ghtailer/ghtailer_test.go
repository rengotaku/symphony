package ghtailer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRec struct {
	calls []recCall
}

type recCall struct {
	subcommand string
	endpoint   string
	repo       string
	exitCode   int
	durationMs int64
	calledAt   time.Time
}

func (f *fakeRec) RecordGitHubAPICall(_ context.Context, sub, ep, repo string, exit int, dur int64, at time.Time) error {
	f.calls = append(f.calls, recCall{sub, ep, repo, exit, dur, at})
	return nil
}

// writeLog creates a log file containing the given lines (each newline-terminated)
// and returns its path. The file is auto-cleaned via t.Cleanup.
func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "action.log")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}
	return p
}

func TestTail_ForwardsGhInvokeRows(t *testing.T) {
	rec := &fakeRec{}
	path := writeLog(t,
		`{"ts":"2026-05-28T01:02:03.123Z","kind":"gh_invoke","subcommand":"pr view","endpoint":"","repo":"owner/repo","exit_code":0,"duration_ms":42,"is_write":false,"command":"gh pr view 1"}`,
		`{"ts":"2026-05-28T01:02:04.456Z","kind":"gh_invoke","subcommand":"api","endpoint":"repos/owner/repo/issues/1/comments","repo":"","exit_code":0,"duration_ms":210,"is_write":true,"command":"gh api ..."}`,
	)
	n, err := Tail(context.Background(), rec, path)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	if got, want := rec.calls[0].subcommand, "pr view"; got != want {
		t.Errorf("row0 subcommand = %q, want %q", got, want)
	}
	if got, want := rec.calls[0].repo, "owner/repo"; got != want {
		t.Errorf("row0 repo = %q, want %q", got, want)
	}
	if got, want := rec.calls[0].durationMs, int64(42); got != want {
		t.Errorf("row0 duration = %d, want %d", got, want)
	}
	if got, want := rec.calls[1].subcommand, "api"; got != want {
		t.Errorf("row1 subcommand = %q, want %q", got, want)
	}
	if got, want := rec.calls[1].endpoint, "repos/owner/repo/issues/1/comments"; got != want {
		t.Errorf("row1 endpoint = %q, want %q", got, want)
	}
	want0, _ := time.Parse(time.RFC3339Nano, "2026-05-28T01:02:03.123Z")
	if !rec.calls[0].calledAt.Equal(want0) {
		t.Errorf("row0 calledAt = %v, want %v", rec.calls[0].calledAt, want0)
	}
}

func TestTail_SkipsNonGhInvokeLines(t *testing.T) {
	rec := &fakeRec{}
	path := writeLog(t,
		`{"ts":"2026-05-28T00:00:00Z","kind":"git_push","command":"git push origin HEAD"}`,
		`not a json line`,
		``,
		`{"ts":"2026-05-28T00:00:01Z","kind":"gh_invoke","subcommand":"pr edit","endpoint":"","repo":"","exit_code":0,"duration_ms":50,"is_write":true,"command":"gh pr edit ..."}`,
	)
	n, err := Tail(context.Background(), rec, path)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1 (only gh_invoke row counted)", n)
	}
	if rec.calls[0].subcommand != "pr edit" {
		t.Errorf("subcommand = %q, want pr edit", rec.calls[0].subcommand)
	}
}

func TestTail_TolerantOfBadJSON(t *testing.T) {
	rec := &fakeRec{}
	// One valid line, one truncated/garbage line. The truncated line must
	// not abort the whole tail — the valid one still lands in the recorder.
	path := writeLog(t,
		`{"ts":"2026-05-28T00:00:00Z","kind":"gh_invoke","subcommand":"pr view","endpoint":"","repo":"","exit_code":0,"duration_ms":1,"is_write":false,"command":"gh pr view"}`,
		`{"ts":"2026-`, // truncated
	)
	n, err := Tail(context.Background(), rec, path)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
}

func TestTail_MissingFileIsNoOp(t *testing.T) {
	rec := &fakeRec{}
	n, err := Tail(context.Background(), rec, filepath.Join(t.TempDir(), "missing.log"))
	if err != nil {
		t.Fatalf("Tail returned err for missing file: %v", err)
	}
	if n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("expected no recorder calls, got %d", len(rec.calls))
	}
}

func TestTail_NilRecorderIsNoOp(t *testing.T) {
	path := writeLog(t,
		`{"ts":"2026-05-28T00:00:00Z","kind":"gh_invoke","subcommand":"pr view","endpoint":"","repo":"","exit_code":0,"duration_ms":1,"is_write":false,"command":"gh pr view"}`,
	)
	n, err := Tail(context.Background(), nil, path)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
}

func TestTail_EmptyPathIsNoOp(t *testing.T) {
	rec := &fakeRec{}
	n, err := Tail(context.Background(), rec, "")
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
}

func TestTail_FallsBackToNowOnBadTimestamp(t *testing.T) {
	rec := &fakeRec{}
	path := writeLog(t,
		`{"ts":"not-a-timestamp","kind":"gh_invoke","subcommand":"pr view","endpoint":"","repo":"","exit_code":0,"duration_ms":1,"is_write":false,"command":"gh pr view"}`,
	)
	before := time.Now().UTC()
	n, err := Tail(context.Background(), rec, path)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
	if rec.calls[0].calledAt.Before(before.Add(-1 * time.Second)) {
		t.Errorf("fallback calledAt = %v, expected near now", rec.calls[0].calledAt)
	}
}
