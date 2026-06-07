package githubapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testGHError implements ghCLIError for unit tests without running a real process.
type testGHError struct {
	code   int
	stderr string
}

func (e *testGHError) Error() string     { return fmt.Sprintf("exit status %d", e.code) }
func (e *testGHError) ExitCode() int     { return e.code }
func (e *testGHError) StderrMsg() string { return e.stderr }

// fakeGHRunner is an in-process fake for ghAPIRunner.
type fakeGHRunner struct {
	// responses maps "repos/owner/repo/pulls/N" → response.
	responses map[string]fakeResponse

	inflight     atomic.Int32
	peakInflight atomic.Int32
}

type fakeResponse struct {
	out []byte
	err error
}

func (r *fakeGHRunner) Output(ctx context.Context, args ...string) ([]byte, error) {
	if len(args) < 2 || args[0] != "api" {
		return nil, fmt.Errorf("unexpected args: %v", args)
	}
	endpoint := args[1]

	r.inflight.Add(1)
	defer r.inflight.Add(-1)

	// Track peak inflight.
	for {
		cur := r.inflight.Load()
		peak := r.peakInflight.Load()
		if cur <= peak {
			break
		}
		if r.peakInflight.CompareAndSwap(peak, cur) {
			break
		}
	}

	resp, ok := r.responses[endpoint]
	if !ok {
		return nil, &testGHError{code: 1, stderr: "HTTP 404: Not Found"}
	}
	return resp.out, resp.err
}

func newFake(responses map[string]fakeResponse) *fakeGHRunner {
	return &fakeGHRunner{responses: responses}
}

func newClient(fake *fakeGHRunner) *ghPRStateClient {
	return &ghPRStateClient{gh: fake, concurrency: defaultConcurrency}
}

func openJSON() []byte   { return []byte(`{"state":"open","merged":false}`) }
func mergedJSON() []byte { return []byte(`{"state":"closed","merged":true}`) }
func closedJSON() []byte { return []byte(`{"state":"closed","merged":false}`) }

func ep(owner, repo string, number int) string {
	return fmt.Sprintf("repos/%s/%s/pulls/%d", owner, repo, number)
}

// ---- GetPRState tests ----

func TestGetPRState_Open(t *testing.T) {
	fake := newFake(map[string]fakeResponse{ep("o", "r", 1): {out: openJSON()}})
	state, err := newClient(fake).GetPRState(context.Background(), "o", "r", 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if state != Open {
		t.Errorf("got %v, want Open", state)
	}
}

func TestGetPRState_Merged(t *testing.T) {
	fake := newFake(map[string]fakeResponse{ep("o", "r", 2): {out: mergedJSON()}})
	state, err := newClient(fake).GetPRState(context.Background(), "o", "r", 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if state != Merged {
		t.Errorf("got %v, want Merged", state)
	}
}

func TestGetPRState_Closed(t *testing.T) {
	fake := newFake(map[string]fakeResponse{ep("o", "r", 3): {out: closedJSON()}})
	state, err := newClient(fake).GetPRState(context.Background(), "o", "r", 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if state != Closed {
		t.Errorf("got %v, want Closed", state)
	}
}

func TestGetPRState_NotFound_Explicit(t *testing.T) {
	fake := newFake(map[string]fakeResponse{
		ep("o", "r", 4): {err: &testGHError{code: 1, stderr: "HTTP 404: Not Found"}},
	})
	_, err := newClient(fake).GetPRState(context.Background(), "o", "r", 4)
	if !errors.Is(err, ErrPRNotFound) {
		t.Errorf("got %v, want ErrPRNotFound", err)
	}
}

func TestGetPRState_NotFound_DefaultMissing(t *testing.T) {
	// No entry → default 404 response from fakeGHRunner.
	fake := newFake(map[string]fakeResponse{})
	_, err := newClient(fake).GetPRState(context.Background(), "o", "r", 99)
	if !errors.Is(err, ErrPRNotFound) {
		t.Errorf("got %v, want ErrPRNotFound", err)
	}
}

func TestGetPRState_RateLimited(t *testing.T) {
	fake := newFake(map[string]fakeResponse{
		ep("o", "r", 5): {err: &testGHError{code: 403, stderr: "403 API rate limit exceeded"}},
	})
	_, err := newClient(fake).GetPRState(context.Background(), "o", "r", 5)

	var rl *ErrRateLimited
	if !errors.As(err, &rl) {
		t.Errorf("got %v, want *ErrRateLimited", err)
	}
	if !errors.Is(err, ErrRateLimitedSentinel) {
		t.Errorf("errors.Is(err, ErrRateLimitedSentinel) = false, want true")
	}
}

func TestGetPRState_APIError(t *testing.T) {
	fake := newFake(map[string]fakeResponse{
		ep("o", "r", 6): {err: &testGHError{code: 500, stderr: "Internal Server Error"}},
	})
	_, err := newClient(fake).GetPRState(context.Background(), "o", "r", 6)

	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Errorf("got %v, want *APIError", err)
	}
	if apiErr.StatusCode != 500 {
		t.Errorf("StatusCode = %d, want 500", apiErr.StatusCode)
	}
}

// ---- PRState.String() ----

func TestPRState_String(t *testing.T) {
	cases := []struct {
		s    PRState
		want string
	}{
		{Open, "Open"},
		{Closed, "Closed"},
		{Merged, "Merged"},
		{PRState(99), "PRState(99)"},
	}
	for _, c := range cases {
		if got := c.s.String(); got != c.want {
			t.Errorf("PRState(%d).String() = %q, want %q", int(c.s), got, c.want)
		}
	}
}

// ---- parseGHPRResponse ----

func TestParseGHPRResponse_UnknownState(t *testing.T) {
	// Unknown state should fall back to Closed (safe side).
	out := []byte(`{"state":"unknown_future_state","merged":false}`)
	state, err := parseGHPRResponse(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if state != Closed {
		t.Errorf("got %v, want Closed", state)
	}
}

func TestParseGHPRResponse_MissingMerged(t *testing.T) {
	// merged field absent → false → Closed
	out := []byte(`{"state":"closed"}`)
	state, err := parseGHPRResponse(out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if state != Closed {
		t.Errorf("got %v, want Closed", state)
	}
}

func TestParseGHPRResponse_InvalidJSON(t *testing.T) {
	_, err := parseGHPRResponse([]byte("not-json"))
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

// ---- GetPRStates ----

func TestGetPRStates_ConcurrencyLimit(t *testing.T) {
	const n = 20
	const concurrency = 4

	responses := make(map[string]fakeResponse, n)
	refs := make([]PRRef, n)
	for i := range n {
		responses[ep("o", "r", i+1)] = fakeResponse{out: openJSON()}
		refs[i] = PRRef{Owner: "o", Repo: "r", Number: i + 1}
	}

	fake := newFake(responses)
	client := &ghPRStateClient{gh: fake, concurrency: concurrency}

	states, err := client.GetPRStates(context.Background(), refs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(states) != n {
		t.Errorf("got %d states, want %d", len(states), n)
	}
	if peak := fake.peakInflight.Load(); peak > int32(concurrency) {
		t.Errorf("peak inflight = %d, want ≤ %d", peak, concurrency)
	}
}

func TestGetPRStates_Dedup(t *testing.T) {
	// Submit 3 refs where all 3 are duplicates; only 1 API call should be made.
	callCount := atomic.Int32{}
	fake := newFake(map[string]fakeResponse{
		ep("o", "r", 1): {out: openJSON()},
	})
	client := &ghPRStateClient{
		gh:          &countingRunner{inner: fake, count: &callCount},
		concurrency: 4,
	}

	refs := []PRRef{
		{Owner: "o", Repo: "r", Number: 1},
		{Owner: "o", Repo: "r", Number: 1},
		{Owner: "o", Repo: "r", Number: 1},
	}
	states, err := client.GetPRStates(context.Background(), refs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(states) != 1 {
		t.Errorf("got %d states, want 1", len(states))
	}
	if got := callCount.Load(); got != 1 {
		t.Errorf("API called %d times, want 1 (dedup)", got)
	}
}

func TestGetPRStates_PartialFailure(t *testing.T) {
	// One succeeds, one returns 404. GetPRStates should return both the
	// successful state and a non-nil error.
	responses := map[string]fakeResponse{
		ep("o", "r", 1): {out: openJSON()},
		ep("o", "r", 2): {err: &testGHError{code: 1, stderr: "HTTP 404: Not Found"}},
	}
	client := &ghPRStateClient{gh: newFake(responses), concurrency: 4}

	refs := []PRRef{
		{Owner: "o", Repo: "r", Number: 1},
		{Owner: "o", Repo: "r", Number: 2},
	}
	states, err := client.GetPRStates(context.Background(), refs)
	if err == nil {
		t.Error("expected error for partial failure")
	}
	ref1 := PRRef{Owner: "o", Repo: "r", Number: 1}
	if states[ref1] != Open {
		t.Errorf("PR#1 state = %v, want Open", states[ref1])
	}
}

func TestGetPRStates_ContextCancel(t *testing.T) {
	// Ensures GetPRStates returns promptly on context cancellation.
	const n = 100
	responses := make(map[string]fakeResponse, n)
	refs := make([]PRRef, n)
	for i := range n {
		responses[ep("o", "r", i+1)] = fakeResponse{out: openJSON()}
		refs[i] = PRRef{Owner: "o", Repo: "r", Number: i + 1}
	}

	client := &ghPRStateClient{gh: newFake(responses), concurrency: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()

	// Must return (not hang); we don't assert on the result.
	_, _ = client.GetPRStates(ctx, refs)
}

// ---- dedup ----

func TestDedup_RemovesDuplicates(t *testing.T) {
	refs := []PRRef{
		{Owner: "o", Repo: "r", Number: 1},
		{Owner: "o", Repo: "r", Number: 2},
		{Owner: "o", Repo: "r", Number: 1},
	}
	got := dedup(refs)
	if len(got) != 2 {
		t.Errorf("dedup result len = %d, want 2", len(got))
	}
}

func TestDedup_EmptyInput(t *testing.T) {
	got := dedup(nil)
	if len(got) != 0 {
		t.Errorf("dedup(nil) len = %d, want 0", len(got))
	}
}

// ---- ErrRateLimited ----

func TestErrRateLimited_ErrorString(t *testing.T) {
	e := &ErrRateLimited{}
	if e.Error() == "" {
		t.Error("ErrRateLimited.Error() should not be empty")
	}

	future := time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC)
	e2 := &ErrRateLimited{RetryAfter: future}
	if !strings.Contains(e2.Error(), "retry after") {
		t.Errorf("ErrRateLimited with RetryAfter should mention retry: %s", e2.Error())
	}
}

// ---- classifyByCLIError edge cases ----

func TestClassifyByCLIError_404ViaMessage(t *testing.T) {
	err := classifyByCLIError(&testGHError{code: 1, stderr: "not found"})
	if !errors.Is(err, ErrPRNotFound) {
		t.Errorf("got %v, want ErrPRNotFound", err)
	}
}

func TestClassifyByCLIError_RateLimit403(t *testing.T) {
	err := classifyByCLIError(&testGHError{code: 403, stderr: "API rate limit exceeded for ..."})
	var rl *ErrRateLimited
	if !errors.As(err, &rl) {
		t.Errorf("got %v, want *ErrRateLimited", err)
	}
}

func TestClassifyByCLIError_GenericError(t *testing.T) {
	err := classifyByCLIError(&testGHError{code: 500, stderr: "Internal Server Error"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Errorf("got %v, want *APIError", err)
	}
	if apiErr.StatusCode != 500 {
		t.Errorf("StatusCode = %d, want 500", apiErr.StatusCode)
	}
}

// ---- helpers ----

// countingRunner wraps a ghAPIRunner and counts Output calls.
type countingRunner struct {
	inner ghAPIRunner
	count *atomic.Int32
}

func (c *countingRunner) Output(ctx context.Context, args ...string) ([]byte, error) {
	c.count.Add(1)
	return c.inner.Output(ctx, args...)
}
