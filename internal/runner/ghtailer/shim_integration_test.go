package ghtailer

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestShim_ProducesGhInvokeLine drives the sandbox PATH shim (sandbox/bin/gh)
// with a tiny stub `gh` and checks the JSONL line it appends. The Tail
// function then reads the same file and forwards the recorder call, which
// is the contract end-to-end: shim writes → tailer reads → recorder sees.
//
// Lives alongside the Go tailer so `go test ./internal/runner/ghtailer/...`
// covers both halves of #416 in one shot.
func TestShim_ProducesGhInvokeLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shim is a zsh PATH shim; not runnable on Windows test runners")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed in test env")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed in test env")
	}

	shim := repoFile(t, "sandbox/bin/gh")

	dir := t.TempDir()
	// Stub `gh` the shim should delegate to. Writes a marker so we can
	// assert the shim actually invoked it (not just emitted a row).
	stubPath := filepath.Join(dir, "stub-gh")
	stubScript := "#!/bin/sh\nprintf 'STUB\\n'\necho \"$@\" > " + filepath.Join(dir, "stub-args.txt") + "\nexit 0\n"
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil {
		t.Fatalf("write stub gh: %v", err)
	}

	logPath := filepath.Join(dir, "action.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create log: %v", err)
	}

	cmd := exec.Command("zsh", shim, "pr", "view", "1", "--repo", "owner/repo")
	cmd.Env = append(os.Environ(),
		"SYMPHONY_ACTION_LOG="+logPath,
		"SYMPHONY_REAL_GH="+stubPath,
		"PATH="+dir+":"+os.Getenv("PATH"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shim run: %v\noutput: %s", err, out)
	} else if !strings.Contains(string(out), "STUB") {
		t.Fatalf("stub not invoked; output: %s", out)
	}

	body, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if len(body) == 0 {
		t.Fatalf("log is empty; shim did not append")
	}

	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d:\n%s", len(lines), body)
	}

	var row map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatalf("parse shim line: %v\nline: %s", err, lines[0])
	}
	mustString(t, row, "kind", "gh_invoke")
	mustString(t, row, "subcommand", "pr view")
	mustString(t, row, "repo", "owner/repo")
	// pr view is a read; the shim must NOT classify it as a write.
	if v, ok := row["is_write"].(bool); !ok || v {
		t.Errorf("is_write = %v, want false", row["is_write"])
	}

	// End-to-end: feed the shim's log through Tail.
	rec := &fakeRec{}
	n, err := Tail(context.Background(), rec, logPath)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n != 1 || len(rec.calls) != 1 {
		t.Fatalf("Tail forwarded %d rows, recorder got %d, want both 1", n, len(rec.calls))
	}
	if rec.calls[0].subcommand != "pr view" {
		t.Errorf("recorder subcommand = %q, want pr view", rec.calls[0].subcommand)
	}
	if rec.calls[0].repo != "owner/repo" {
		t.Errorf("recorder repo = %q, want owner/repo", rec.calls[0].repo)
	}
}

// TestShim_TagsWriteForApiPost verifies the shim's is_write classification
// for the trickiest case: `gh api ... -X POST`. The subcommand stored on
// the row will be "api repos/.../comments" (Go-side extractEndpointAndRepo
// folds endpoint into subcommand), so a naive case-match would miss it;
// the shim derives is_write from top_cmd ($1) + verb ($2) separately
// from subcommand, which this test pins.
func TestShim_TagsWriteForApiPost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zsh-only")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}

	shim := repoFile(t, "sandbox/bin/gh")
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub-gh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("stub: %v", err)
	}
	logPath := filepath.Join(dir, "action.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create log: %v", err)
	}

	cmd := exec.Command("zsh", shim, "api",
		"repos/owner/repo/issues/1/comments",
		"-X", "POST",
		"-H", "Authorization: token shhh",
		"-f", "body=hello",
	)
	cmd.Env = append(os.Environ(),
		"SYMPHONY_ACTION_LOG="+logPath,
		"SYMPHONY_REAL_GH="+stub,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shim: %v\n%s", err, out)
	}

	body, _ := os.ReadFile(logPath)
	var row map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(body))), &row); err != nil {
		t.Fatalf("parse: %v\nbody=%s", err, body)
	}
	if v, ok := row["is_write"].(bool); !ok || !v {
		t.Errorf("is_write = %v, want true (api with -X POST)", row["is_write"])
	}
	mustString(t, row, "endpoint", "repos/owner/repo/issues/1/comments")

	// Authorization arg must not appear verbatim in the command echo. The
	// shim replaces it with "Authorization: REDACTED" / "REDACTED".
	cmdEcho, _ := row["command"].(string)
	if strings.Contains(cmdEcho, "shhh") {
		t.Errorf("token leaked into command echo: %s", cmdEcho)
	}
}

// TestShim_PreservesExitCode pins the failure-isolation rule from #416:
// the shim must return the real gh's exit code unchanged. Recording is
// best-effort and must never alter caller-visible behavior.
func TestShim_PreservesExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zsh-only")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}

	shim := repoFile(t, "sandbox/bin/gh")
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub-gh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatalf("stub: %v", err)
	}
	logPath := filepath.Join(dir, "action.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create log: %v", err)
	}

	cmd := exec.Command("zsh", shim, "pr", "view", "1")
	cmd.Env = append(os.Environ(),
		"SYMPHONY_ACTION_LOG="+logPath,
		"SYMPHONY_REAL_GH="+stub,
	)
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected ExitError, got %v", err)
	}
	if exitErr.ExitCode() != 42 {
		t.Fatalf("exit code = %d, want 42", exitErr.ExitCode())
	}

	body, _ := os.ReadFile(logPath)
	if !strings.Contains(string(body), `"exit_code":42`) {
		t.Errorf("exit_code not propagated to log row: %s", body)
	}
}

func mustString(t *testing.T, row map[string]any, key, want string) {
	t.Helper()
	got, _ := row[key].(string)
	if got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

// repoFile resolves a path relative to the repo root (two levels up from
// internal/runner/ghtailer/). t.Fatalf if the file isn't there — that
// would mean a stale path or a botched checkout, not a flake.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	// _test.go runs with cwd = package dir.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	p := filepath.Join(root, rel)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s missing under repo root %s: %v", rel, root, err)
	}
	return p
}
