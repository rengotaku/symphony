package contextdoc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSyncFromGitHub_FirstRunWritesFiles(t *testing.T) {
	server := newTreeServer(t)
	defer server.Close()

	home := t.TempDir()
	doer := &http.Client{Transport: &redirectTransport{server: server}}

	res, err := SyncFromGitHub(context.Background(), doer, home, "o", "r", 120, false)
	if err != nil {
		t.Fatalf("SyncFromGitHub: %v", err)
	}
	if !res.WroteIndex {
		t.Errorf("expected WroteIndex=true on first run")
	}
	if len(res.WroteSubIssue) == 0 {
		t.Errorf("expected at least one sub-issue written, got %d", len(res.WroteSubIssue))
	}
	if !IndexExists(home, "o", "r", 100) {
		t.Errorf("expected index for top-level #100 to exist")
	}
}

func TestSyncFromGitHub_SkipsWhenIndexPresent(t *testing.T) {
	server := newTreeServer(t)
	defer server.Close()

	home := t.TempDir()
	doer := &http.Client{Transport: &redirectTransport{server: server}}

	// Pre-create index so the call should no-op.
	if err := WriteIndex(home, "o", "r", 100, []byte("pre-existing")); err != nil {
		t.Fatalf("seed index: %v", err)
	}

	res, err := SyncFromGitHub(context.Background(), doer, home, "o", "r", 120, false)
	if err != nil {
		t.Fatalf("SyncFromGitHub: %v", err)
	}
	if res.WroteIndex {
		t.Errorf("expected WroteIndex=false when index exists and force=false")
	}
}

func TestSyncFromGitHub_ForceOverwritesIndex(t *testing.T) {
	server := newTreeServer(t)
	defer server.Close()

	home := t.TempDir()
	doer := &http.Client{Transport: &redirectTransport{server: server}}

	if err := WriteIndex(home, "o", "r", 100, []byte("STALE")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	res, err := SyncFromGitHub(context.Background(), doer, home, "o", "r", 100, true)
	if err != nil {
		t.Fatalf("SyncFromGitHub: %v", err)
	}
	if !res.WroteIndex {
		t.Errorf("expected WroteIndex=true with force=true")
	}
	got, err := readIndex(home, "o", "r", 100)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if strings.Contains(got, "STALE") {
		t.Errorf("force did not overwrite; got:\n%s", got)
	}
}

func newTreeServer(_ *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/issues/100"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 100, "title": "top", "body": "top body", "state": "open",
			})
		case strings.HasSuffix(path, "/issues/100/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 110, "title": "sub", "body": "sub body", "state": "open"},
			})
		case strings.HasSuffix(path, "/issues/110"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 110, "title": "sub", "body": "sub body", "state": "open",
				"parent_issue_url": "https://github.com/o/r/issues/100",
			})
		case strings.HasSuffix(path, "/issues/110/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 120, "title": "leaf", "body": "leaf body", "state": "closed"},
			})
		case strings.HasSuffix(path, "/issues/120"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 120, "title": "leaf", "body": "leaf body", "state": "closed",
				"parent_issue_url": "https://github.com/o/r/issues/110",
			})
		case strings.HasSuffix(path, "/issues/120/sub_issues"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

func readIndex(home, owner, repo string, parent int) (string, error) {
	b, err := os.ReadFile(IndexPath(home, owner, repo, parent))
	return string(b), err
}
