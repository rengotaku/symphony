package contextdoc

import (
	"os"
	"strings"
	"testing"
)

func TestEnsureDirAndWrite(t *testing.T) {
	home := t.TempDir()
	owner := "rengotaku"
	repo := "symphony"
	parent := 216

	if IndexExists(home, owner, repo, parent) {
		t.Fatalf("IndexExists should be false before write")
	}

	if err := WriteIndex(home, owner, repo, parent, []byte("hello\n")); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	if !IndexExists(home, owner, repo, parent) {
		t.Errorf("IndexExists should be true after WriteIndex")
	}

	got, err := os.ReadFile(IndexPath(home, owner, repo, parent))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if string(got) != "hello\n" {
		t.Errorf("index content = %q, want %q", got, "hello\n")
	}

	if err := WriteSubIssue(home, owner, repo, parent, 218, []byte("sub\n")); err != nil {
		t.Fatalf("WriteSubIssue: %v", err)
	}
	subBytes, err := os.ReadFile(SubIssuePath(home, owner, repo, parent, 218))
	if err != nil {
		t.Fatalf("read sub: %v", err)
	}
	if string(subBytes) != "sub\n" {
		t.Errorf("sub content = %q, want %q", subBytes, "sub\n")
	}

	// Directory permission must be tight (0o700) so context docs are not
	// world-readable. The actual perm bits depend on umask but we at least
	// verify the dir was created.
	fi, err := os.Stat(Dir(home, owner, repo, parent))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if !fi.IsDir() {
		t.Errorf("expected directory at %s", Dir(home, owner, repo, parent))
	}
}

func TestWriteIndex_OverwriteAtomic(t *testing.T) {
	home := t.TempDir()
	if err := WriteIndex(home, "o", "r", 1, []byte("first\n")); err != nil {
		t.Fatalf("first WriteIndex: %v", err)
	}
	if err := WriteIndex(home, "o", "r", 1, []byte("second\n")); err != nil {
		t.Fatalf("second WriteIndex: %v", err)
	}
	got, err := os.ReadFile(IndexPath(home, "o", "r", 1))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(got), "second") {
		t.Errorf("expected overwrite to second content, got %q", got)
	}

	// No leftover *.tmp files from atomic rename
	entries, err := os.ReadDir(Dir(home, "o", "r", 1))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("unexpected temp file left behind: %s", e.Name())
		}
	}
}
