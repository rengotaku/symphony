package contextdoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// redirectTransport rewrites api.github.com requests to a local test server.
type redirectTransport struct {
	server *httptest.Server
}

func (r *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(r.server.URL + req.URL.RequestURI())
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.URL = u
	req.Host = u.Host
	return http.DefaultTransport.RoundTrip(req)
}

func TestParseGitHubIssueURL(t *testing.T) {
	cases := []struct {
		url     string
		number  int
		owner   string
		repo    string
		wantErr bool
	}{
		{"https://github.com/rengotaku/symphony/issues/216", 216, "rengotaku", "symphony", false},
		{"http://github.com/o/r/issues/1", 1, "o", "r", false},
		// REST API form (what parent_issue_url actually contains) — #728.
		{"https://api.github.com/repos/rengotaku/symphony/issues/611", 611, "rengotaku", "symphony", false},
		{"http://api.github.com/repos/o/r/issues/7", 7, "o", "r", false},
		{"https://github.com/o/r/pulls/1", 0, "", "", true},
		{"https://github.com/o/r/issues/notanumber", 0, "", "", true},
		{"not a url", 0, "", "", true},
	}
	for _, c := range cases {
		t.Run(c.url, func(t *testing.T) {
			n, o, r, err := ParseGitHubIssueURL(c.url)
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, c.wantErr)
			}
			if c.wantErr {
				return
			}
			if n != c.number || o != c.owner || r != c.repo {
				t.Errorf("got (%d, %s, %s); want (%d, %s, %s)", n, o, r, c.number, c.owner, c.repo)
			}
		})
	}
}

// TestFetchTree_WalksUpAndDown verifies that FetchTree:
//   - walks from a grandchild up to the top-level parent
//   - flattens every descendant under the top-level into Children
//   - handles 404 on /sub_issues as "no children"
func TestFetchTree_WalksUpAndDown(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path

		// /repos/o/r/issues/<n>           -> issue payload
		// /repos/o/r/issues/<n>/sub_issues -> children list
		switch {
		case strings.HasSuffix(path, "/issues/100"):
			// Top-level parent (no parent_issue_url)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 100, "title": "top", "body": "top body", "state": "open",
			})
		case strings.HasSuffix(path, "/issues/100/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 110, "title": "mid", "body": "mid body", "state": "open"},
			})
		case strings.HasSuffix(path, "/issues/110"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 110, "title": "mid", "body": "mid body", "state": "open",
				// API form is what the GitHub REST API actually returns (#728).
				"parent_issue_url": "https://api.github.com/repos/o/r/issues/100",
			})
		case strings.HasSuffix(path, "/issues/110/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 120, "title": "leaf", "body": "leaf body", "state": "closed"},
			})
		case strings.HasSuffix(path, "/issues/120"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 120, "title": "leaf", "body": "leaf body", "state": "closed",
				"parent_issue_url": "https://api.github.com/repos/o/r/issues/110",
			})
		case strings.HasSuffix(path, "/issues/120/sub_issues"):
			http.NotFound(w, r) // leaf — no descendants
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &http.Client{Transport: &redirectTransport{server: server}}
	tree, err := FetchTree(context.Background(), client, "o", "r", 120)
	if err != nil {
		t.Fatalf("FetchTree: %v", err)
	}
	if tree.TopLevel.Number != 100 {
		t.Errorf("TopLevel = %d, want 100", tree.TopLevel.Number)
	}
	// children of 100 (flat): 110 and 120
	gotChildren := map[int]bool{}
	for _, c := range tree.Children {
		gotChildren[c.Number] = true
	}
	if !gotChildren[110] || !gotChildren[120] {
		t.Errorf("expected children {110,120}, got %#v", gotChildren)
	}
	if gotChildren[100] {
		t.Errorf("top-level must not appear in Children")
	}
	if calls == 0 {
		t.Errorf("server received no requests")
	}
}

func TestFetchTree_TopLevelInput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/issues/50"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 50, "title": "solo", "body": "b", "state": "open",
			})
		case strings.HasSuffix(path, "/issues/50/sub_issues"):
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tree, err := FetchTree(context.Background(),
		&http.Client{Transport: &redirectTransport{server: server}}, "o", "r", 50)
	if err != nil {
		t.Fatalf("FetchTree: %v", err)
	}
	if tree.TopLevel.Number != 50 {
		t.Errorf("TopLevel = %d, want 50", tree.TopLevel.Number)
	}
	if len(tree.Children) != 0 {
		t.Errorf("expected no children, got %d", len(tree.Children))
	}
}

// TestFetchTree_RateLimitForbidden verifies that a 403 response with
// X-RateLimit-Remaining: 0 is surfaced as a *RateLimitError.
func TestFetchTree_RateLimitForbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintln(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer server.Close()

	_, err := FetchTree(context.Background(),
		&http.Client{Transport: &redirectTransport{server: server}}, "o", "r", 1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var rlErr *RateLimitError
	if !errors.As(err, &rlErr) {
		t.Fatalf("expected *RateLimitError, got %T: %v", err, err)
	}
	if rlErr.StatusCode != http.StatusForbidden {
		t.Errorf("StatusCode = %d, want %d", rlErr.StatusCode, http.StatusForbidden)
	}
	if rlErr.RetryAfter != 60*time.Second {
		t.Errorf("RetryAfter = %s, want 60s", rlErr.RetryAfter)
	}
}

// TestFetchTree_RateLimitTooManyRequests verifies that a 429 response is
// surfaced as a *RateLimitError regardless of the X-RateLimit-Remaining header.
func TestFetchTree_RateLimitTooManyRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprintln(w, `{"message":"secondary rate limit"}`)
	}))
	defer server.Close()

	_, err := FetchTree(context.Background(),
		&http.Client{Transport: &redirectTransport{server: server}}, "o", "r", 1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var rlErr *RateLimitError
	if !errors.As(err, &rlErr) {
		t.Fatalf("expected *RateLimitError, got %T: %v", err, err)
	}
	if rlErr.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want %d", rlErr.StatusCode, http.StatusTooManyRequests)
	}
}

// TestFetchTree_Forbidden403NonRateLimit verifies that a plain 403 (without
// X-RateLimit-Remaining: 0) is NOT treated as a RateLimitError.
func TestFetchTree_Forbidden403NonRateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintln(w, `{"message":"forbidden"}`)
	}))
	defer server.Close()

	_, err := FetchTree(context.Background(),
		&http.Client{Transport: &redirectTransport{server: server}}, "o", "r", 1)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var rlErr *RateLimitError
	if errors.As(err, &rlErr) {
		t.Fatalf("plain 403 must not be *RateLimitError, got %v", rlErr)
	}
}

func TestFetchTree_ParentChainCycle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Every issue points to itself as parent — guaranteed cycle.
		// FetchTree should give up at maxParentDepth and return an error.
		path := r.URL.Path
		var num int
		_, _ = fmt.Sscanf(path, "/repos/o/r/issues/%d", &num)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": num, "title": "x", "body": "b", "state": "open",
			"parent_issue_url": fmt.Sprintf("https://api.github.com/repos/o/r/issues/%d", num+1),
		})
	}))
	defer server.Close()

	_, err := FetchTree(context.Background(),
		&http.Client{Transport: &redirectTransport{server: server}}, "o", "r", 1)
	if err == nil {
		t.Fatalf("expected error on cycle, got nil")
	}
}
