package contextdoc

import (
	"path/filepath"
	"testing"
)

func TestPaths(t *testing.T) {
	home := "/home/takuya"
	owner := "rengotaku"
	repo := "symphony"
	parent := 216

	wantDir := filepath.Join(home, ".symphony", "context", owner, repo, "216")
	if got := Dir(home, owner, repo, parent); got != wantDir {
		t.Errorf("Dir = %q, want %q", got, wantDir)
	}

	wantIndex := filepath.Join(wantDir, "_index.md")
	if got := IndexPath(home, owner, repo, parent); got != wantIndex {
		t.Errorf("IndexPath = %q, want %q", got, wantIndex)
	}

	wantSub := filepath.Join(wantDir, "218.md")
	if got := SubIssuePath(home, owner, repo, parent, 218); got != wantSub {
		t.Errorf("SubIssuePath = %q, want %q", got, wantSub)
	}
}
