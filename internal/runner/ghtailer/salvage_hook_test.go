package ghtailer

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSalvageHook_FlagsReadOnlyTurnsAsNoAction pins the #416 salvage
// upgrade: the sandbox PATH shim now appends gh_invoke lines for read-only
// `gh` calls too, so the pre-#416 "non-empty log == action recorded"
// heuristic in check-action-recorded.sh would mask a turn where claude
// only read state and never wrote anything. The hook must instead grep
// for write markers (git_push OR gh_invoke with is_write:true).
func TestSalvageHook_FlagsReadOnlyTurnsAsNoAction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zsh-only hook")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}

	hook := repoFile(t, "sandbox/hooks/check-action-recorded.sh")
	dir := t.TempDir()

	cases := []struct {
		name     string
		logBody  string
		wantFlag bool // true == flag file ends up containing "1\n"
	}{
		{
			name:     "read-only gh_invoke only",
			logBody:  `{"ts":"2026-05-28T00:00:00Z","kind":"gh_invoke","subcommand":"pr view","is_write":false,"command":"gh pr view 1"}` + "\n",
			wantFlag: true,
		},
		{
			name:     "write gh_invoke",
			logBody:  `{"ts":"2026-05-28T00:00:00Z","kind":"gh_invoke","subcommand":"pr edit","is_write":true,"command":"gh pr edit 1"}` + "\n",
			wantFlag: false,
		},
		{
			name:     "git_push only",
			logBody:  `{"ts":"2026-05-28T00:00:00Z","kind":"git_push","command":"git push origin HEAD"}` + "\n",
			wantFlag: false,
		},
		{
			name:     "empty log",
			logBody:  "",
			wantFlag: true,
		},
		{
			name:     "mixed reads + one write",
			logBody:  `{"ts":"2026-05-28T00:00:00Z","kind":"gh_invoke","subcommand":"pr view","is_write":false,"command":"gh pr view 1"}` + "\n" + `{"ts":"2026-05-28T00:00:01Z","kind":"gh_invoke","subcommand":"pr edit","is_write":true,"command":"gh pr edit 1"}` + "\n",
			wantFlag: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := filepath.Join(dir, tc.name+"-action.log")
			flagPath := filepath.Join(dir, tc.name+"-no_action.flag")
			if err := os.WriteFile(logPath, []byte(tc.logBody), 0o600); err != nil {
				t.Fatalf("write log: %v", err)
			}
			// Pre-create the flag file empty (matches what ensureRunStateDir
			// does on the host side).
			if err := os.WriteFile(flagPath, nil, 0o600); err != nil {
				t.Fatalf("write flag: %v", err)
			}

			cmd := exec.Command("zsh", hook)
			cmd.Env = append(os.Environ(),
				"SYMPHONY_ACTION_LOG="+logPath,
				"SYMPHONY_NO_ACTION_FLAG="+flagPath,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("hook: %v\n%s", err, out)
			}
			body, err := os.ReadFile(flagPath)
			if err != nil {
				t.Fatalf("read flag: %v", err)
			}
			gotFlag := strings.TrimSpace(string(body)) == "1"
			if gotFlag != tc.wantFlag {
				t.Errorf("flag set = %v, want %v (body=%q)", gotFlag, tc.wantFlag, body)
			}
		})
	}
}
