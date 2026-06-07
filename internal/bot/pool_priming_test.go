package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"symphony/internal/runner/pool"
)

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return ts
}

func TestFormatPriming_HeaderAndBody(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 42, Phase: pool.PhaseQA}
	got := FormatPriming(key, "## Goal\n\nshipping", nil, 0, 0, 0)
	if !strings.Contains(got, "o/r#42") {
		t.Errorf("priming missing key marker: %q", got)
	}
	if !strings.Contains(got, "## Issue body") {
		t.Errorf("priming missing body section: %q", got)
	}
	if !strings.Contains(got, "shipping") {
		t.Errorf("priming missing body content: %q", got)
	}
	if strings.Contains(got, "## Recent comments") {
		t.Errorf("priming should not include comments section when none supplied")
	}
}

func TestFormatPriming_EmptyBodyEmptyCommentsReturnsEmpty(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA}
	if got := FormatPriming(key, "", nil, 0, 0, 0); got != "" {
		t.Errorf("empty issue + no comments must yield empty priming, got %q", got)
	}
}

func TestFormatPriming_CommentsSortedAscendingAndCapped(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA}
	comments := []ghIssueComment{
		{Body: "C2", User: &commentUser{Login: "bob"}, CreatedAt: mustParseTime(t, "2026-06-07T08:00:00Z")},
		{Body: "C1", User: &commentUser{Login: "alice"}, CreatedAt: mustParseTime(t, "2026-06-07T07:00:00Z")},
		{Body: "C3", User: &commentUser{Login: "carol"}, CreatedAt: mustParseTime(t, "2026-06-07T09:00:00Z")},
	}
	// maxComments=2 → only the 2 most recent (C2, C3) survive.
	got := FormatPriming(key, "body", comments, 2, 0, 0)

	if !strings.Contains(got, "latest 2 of 3") {
		t.Errorf("priming missing 'latest 2 of 3' note: %q", got)
	}
	if !strings.Contains(got, "1 earlier omitted") {
		t.Errorf("priming missing omission note: %q", got)
	}
	if strings.Contains(got, "C1") {
		t.Errorf("oldest comment C1 must be dropped, got %q", got)
	}
	// Verify order: @bob (C2) before @carol (C3).
	idxBob := strings.Index(got, "@bob")
	idxCarol := strings.Index(got, "@carol")
	if idxBob < 0 || idxCarol < 0 {
		t.Fatalf("expected @bob and @carol in output, got %q", got)
	}
	if idxBob > idxCarol {
		t.Errorf("comments not in ascending order: @bob at %d, @carol at %d", idxBob, idxCarol)
	}
}

func TestFormatPriming_TruncatesLongBodies(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA}
	longBody := strings.Repeat("a", 5000)
	const issueBodyMax = 100
	got := FormatPriming(key, longBody, nil, 0, 0, issueBodyMax)

	if strings.Contains(got, strings.Repeat("a", 5000)) {
		t.Errorf("priming did not truncate long body: %q", got)
	}
	if !strings.Contains(got, primingTruncationMarker) {
		t.Errorf("priming missing truncation marker: %q", got)
	}
}

func TestFormatPriming_HandlesJapaneseMultibyte(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA}
	// 5 Japanese characters (each 3 bytes in UTF-8). Limit to 3 runes.
	body := "あいうえお"
	got := FormatPriming(key, body, nil, 0, 0, 3)

	// Must truncate at rune boundary, not byte boundary.
	if !strings.Contains(got, "あいう") {
		t.Errorf("priming did not preserve first 3 Japanese runes: %q", got)
	}
	if strings.Contains(got, "あいうえ") {
		t.Errorf("priming kept too many runes: %q", got)
	}
	if !strings.Contains(got, primingTruncationMarker) {
		t.Errorf("priming missing truncation marker: %q", got)
	}
}

func TestFormatPriming_UnknownAuthor(t *testing.T) {
	key := pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA}
	comments := []ghIssueComment{
		{Body: "hello", CreatedAt: mustParseTime(t, "2026-06-07T08:00:00Z")}, // User is nil
	}
	got := FormatPriming(key, "", comments, 0, 0, 0)
	if !strings.Contains(got, "@unknown") {
		t.Errorf("nil user must render as @unknown, got %q", got)
	}
}

// TestIssuePrimingProvider_FetchesAndFormats covers the end-to-end path
// from an authenticated http.Client to the formatted snapshot. Uses
// httptest to stub the GitHub REST endpoints.
func TestIssuePrimingProvider_FetchesAndFormats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/42":
			_ = json.NewEncoder(w).Encode(map[string]string{"body": "Issue spec\n\nGoal: ship"})
		case "/repos/o/r/issues/42/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "body": "first thought", "user": map[string]string{"login": "alice"}, "created_at": "2026-06-07T07:00:00Z"},
				{"id": 2, "body": "follow-up", "user": map[string]string{"login": "bob"}, "created_at": "2026-06-07T08:00:00Z"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// The provider hardcodes api.github.com; we override it with a
	// redirecting RoundTripper so the test points at httptest. The
	// redirect rewrites Host only — paths stay intact so the handler
	// switch above matches.
	hc := &http.Client{Transport: &redirectingTransport{base: srv.URL}}
	p := NewIssuePrimingProvider(hc, 0, 0, 0)

	got, err := p.Priming(context.Background(), pool.Key{Owner: "o", Repo: "r", IssueNumber: 42, Phase: pool.PhaseQA})
	if err != nil {
		t.Fatalf("Priming: %v", err)
	}
	if !strings.Contains(got, "o/r#42") {
		t.Errorf("priming missing key: %q", got)
	}
	if !strings.Contains(got, "Goal: ship") {
		t.Errorf("priming missing issue body: %q", got)
	}
	if !strings.Contains(got, "@alice") || !strings.Contains(got, "@bob") {
		t.Errorf("priming missing comment authors: %q", got)
	}
}

// TestIssuePrimingProvider_NilHTTPClient guards a misconfiguration: a nil
// http.Client must surface as an error rather than panicking.
func TestIssuePrimingProvider_NilHTTPClient(t *testing.T) {
	p := NewIssuePrimingProvider(nil, 0, 0, 0)
	_, err := p.Priming(context.Background(), pool.Key{Owner: "o", Repo: "r", IssueNumber: 1, Phase: pool.PhaseQA})
	if err == nil {
		t.Errorf("nil hc must return error, got nil")
	}
}

// redirectingTransport rewrites https://api.github.com → base (the test
// server). Path and query are preserved verbatim.
type redirectingTransport struct {
	base string
}

func (t *redirectingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "api.github.com" {
		req2 := req.Clone(req.Context())
		req2.URL.Scheme = "http"
		req2.URL.Host = strings.TrimPrefix(strings.TrimPrefix(t.base, "http://"), "https://")
		return http.DefaultTransport.RoundTrip(req2)
	}
	return http.DefaultTransport.RoundTrip(req)
}
