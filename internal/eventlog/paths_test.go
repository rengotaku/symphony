package eventlog

import (
	"path/filepath"
	"testing"
)

func TestLogsRoot(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "u")
	got := LogsRoot(home)
	want := filepath.Join(home, ".config", "symphony", "logs")
	if got != want {
		t.Errorf("LogsRoot(%q) = %q, want %q", home, got, want)
	}
}

func TestSanitizeThreadKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"rengotaku/symphony#366", "rengotaku-symphony-366"},
		{"owner//repo##42", "owner-repo-42"},
		{"owner/repo#42", "owner-repo-42"},
		{"a/b/c#1", "a-b-c-1"},
		{"_unknown", "_unknown"},
		{"", "_unknown"},
		{"---", "_unknown"},
		// Filesystem-traversal attempts collapse instead of escaping the
		// bot-events subtree.
		{"../etc/passwd", "etc-passwd"},
		{"/abs/path", "abs-path"},
		// Allowed characters survive; dots collapse (dots dropped from
		// whitelist so `..` cannot survive as a path component).
		{"OK_repo-12", "OK_repo-12"},
		{"foo.bar", "foo-bar"},
	}
	for _, c := range cases {
		got := SanitizeThreadKey(c.in)
		if got != c.want {
			t.Errorf("SanitizeThreadKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
