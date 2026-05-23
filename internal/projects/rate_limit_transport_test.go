package projects

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// recordingSink captures UpsertGitHubRateLimit calls for assertion.
type recordingSink struct {
	calls []rateLimitCall
}

type rateLimitCall struct {
	resource  string
	limit     int
	remaining int
	resetAt   time.Time
}

func (s *recordingSink) UpsertGitHubRateLimit(_ context.Context, resource string, limit, remaining int, resetAt time.Time) error {
	s.calls = append(s.calls, rateLimitCall{resource, limit, remaining, resetAt})
	return nil
}

func TestRateLimitCapturingTransport_CapturesHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "graphql")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4523")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := &recordingSink{}
	transport := &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: sink}
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()

	if len(sink.calls) != 1 {
		t.Fatalf("expected 1 sink call, got %d", len(sink.calls))
	}
	got := sink.calls[0]
	if got.resource != "graphql" {
		t.Errorf("resource = %q, want %q", got.resource, "graphql")
	}
	if got.limit != 5000 {
		t.Errorf("limit = %d, want 5000", got.limit)
	}
	if got.remaining != 4523 {
		t.Errorf("remaining = %d, want 4523", got.remaining)
	}
	if got.resetAt.Unix() != 1700000000 {
		t.Errorf("resetAt.Unix() = %d, want 1700000000", got.resetAt.Unix())
	}
}

func TestRateLimitCapturingTransport_DefaultsResourceToCore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4900")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		// no X-RateLimit-Resource → should default to "core"
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := &recordingSink{}
	transport := &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: sink}
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()

	if len(sink.calls) != 1 {
		t.Fatalf("expected 1 sink call, got %d", len(sink.calls))
	}
	if sink.calls[0].resource != "core" {
		t.Errorf("resource = %q, want %q", sink.calls[0].resource, "core")
	}
}

func TestRateLimitCapturingTransport_SkipsWhenHeadersMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := &recordingSink{}
	transport := &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: sink}
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()

	if len(sink.calls) != 0 {
		t.Errorf("expected 0 sink calls when headers absent, got %d", len(sink.calls))
	}
}

func TestRateLimitCapturingTransport_NilSinkIsNoop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4900")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// nil sink: must not panic
	transport := &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: nil}
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()
}

func TestRateLimitCapturingTransport_PassesThroughResponseUnchanged(t *testing.T) {
	const wantBody = "hello"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4900")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(wantBody))
	}))
	defer srv.Close()

	sink := &recordingSink{}
	transport := &RateLimitCapturingTransport{Base: http.DefaultTransport, Sink: sink}
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
}
