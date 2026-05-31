package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/detectionevent"
	"symphony/internal/metrics"
)

// fakeSink records every MentionEvent passed to Handle.
type fakeSink struct {
	events []MentionEvent
}

func (s *fakeSink) Handle(_ context.Context, ev MentionEvent) error {
	s.events = append(s.events, ev)
	return nil
}

// staticIssuePRLister returns a fixed list of PR numbers keyed by thread key.
type staticIssuePRLister struct {
	prs map[string][]int
}

func (f *staticIssuePRLister) ListIssuePRsByThread(_ context.Context, key string) ([]int, error) {
	return f.prs[key], nil
}

func newInReviewCITestServer(prState, ciStatus, ciConclusion string) *httptest.Server {
	mux := http.NewServeMux()

	mux.HandleFunc("/repos/owner/repo/pulls/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 1,
			"state":  prState,
			"head":   map[string]any{"sha": "abc123"},
		})
	})

	mux.HandleFunc("/repos/owner/repo/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var runs []any
		if ciStatus != "" {
			runs = []any{
				map[string]any{"status": ciStatus, "conclusion": ciConclusion},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": runs})
	})

	return httptest.NewServer(mux)
}

func newCITestRunner(t *testing.T, srv *httptest.Server, sink MentionSink, prs map[string][]int) *InReviewCIRunner {
	t.Helper()
	cfg := func() *config.Config { c := &config.Config{}; c.Set("gh_classic_token", "test-token"); return c }()
	r := NewInReviewCIRunner(cfg, sink, &staticIssuePRLister{prs: prs})
	r.hc = &http.Client{Transport: &rewriteBaseTransport{base: srv.URL}}
	return r
}

// rewriteBaseTransport rewrites requests to target a local test server.
type rewriteBaseTransport struct {
	base string
}

func (t *rewriteBaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme = "http"
	req.URL.Host = req.Host
	// Strip the scheme+host and replace with local server.
	u := *req.URL
	u.Scheme = "http"
	u.Host = t.base[len("http://"):]
	req.URL = &u
	return http.DefaultTransport.RoundTrip(req)
}

func TestInReviewCIRunner_InjectsWhenCIFailing(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	require.Len(t, sink.events, 1, "expected exactly one ci.pass injection")

	ev := sink.events[0]
	assert.Equal(t, "ci.pass", ev.Body)
	assert.Equal(t, config.StatusInReview, ev.ItemStatusOptionID)
	assert.Equal(t, thread, ev.Thread)
	assert.Equal(t, "system", ev.AuthorLogin)
}

func TestInReviewCIRunner_SkipsWhenCIPassing(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "success")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "no injection when CI passes")
}

func TestInReviewCIRunner_SkipsWhenCIRunning(t *testing.T) {
	srv := newInReviewCITestServer("open", "in_progress", "")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "no injection while CI is running")
}

func TestInReviewCIRunner_SkipsWhenNoPRLinked(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{}) // no PRs linked

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "no injection when no linked PR")
}

func TestInReviewCIRunner_SkipsWhenPRClosed(t *testing.T) {
	srv := newInReviewCITestServer("closed", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "no injection when PR is closed")
}

func TestInReviewCIRunner_SkipsWhenNoRuns(t *testing.T) {
	srv := newInReviewCITestServer("open", "", "") // no workflow runs
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "no injection when no CI runs")
}

func TestInReviewCIRunner_NonInReviewItemIsSkipped(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusBacklog, // not In Review
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "non-In-Review item must not trigger CI check")
}

// openTestStore opens an in-memory metrics.Store for tests.
func openTestStore(t *testing.T) *metrics.Store {
	t.Helper()
	s, err := metrics.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestInReviewCIRunner_RecordsSyntheticDetectionEvent verifies that when CI is
// failing and a synthetic ci.pass mention is injected, a detection_events row
// with kind="synthetic" is created and the MentionEvent carries DetectionKind
// and DetectionExternalID (#450).
func TestInReviewCIRunner_RecordsSyntheticDetectionEvent(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	store := openTestStore(t)
	rec := detectionevent.NewRecorder(store)

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})
	r.WithDetectionRecorder(rec)

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	require.Len(t, sink.events, 1, "expected exactly one ci.pass injection")

	ev := sink.events[0]
	assert.Equal(t, "synthetic", ev.DetectionKind, "DetectionKind must be 'synthetic'")
	assert.NotEmpty(t, ev.DetectionExternalID, "DetectionExternalID must be set")
	assert.True(t, strings.HasPrefix(ev.DetectionExternalID, "synthetic-"), "external ID must have synthetic- prefix")

	rows, err := store.ListDetectionEvents(context.Background(), metrics.DetectionEventsFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1, "exactly one detection_events row must be inserted")

	row := rows[0]
	assert.Equal(t, "synthetic", row.Kind)
	assert.Equal(t, thread.String(), row.ThreadKey)
	assert.Equal(t, ev.DetectionExternalID, row.ExternalID)
	assert.Equal(t, "bot.in_review_ci.inject", row.Op)
}

// TestInReviewCIRunner_NilRecorderIsNoOp verifies that a nil detection recorder
// does not cause a panic — detection recording must be optional (#450).
func TestInReviewCIRunner_NilRecorderIsNoOp(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	// No WithDetectionRecorder call — recorder is nil.
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	// Must not panic.
	require.NotPanics(t, func() {
		_ = r.Dispatch(context.Background(), item)
	})
	require.Len(t, sink.events, 1)
}

// ── #516 back-off tests ──────────────────────────────────────────────────────

// fakeQuotaReader is a test double for InReviewCIQuotaReader.
type fakeQuotaReader struct {
	state QuotaState
	err   error
}

func (f *fakeQuotaReader) GetQuota(_ context.Context, _ QuotaKey) (QuotaState, bool, error) {
	return f.state, !f.state.WarningPostedAt.IsZero(), f.err
}

// sequentialSink returns the provided errors in order; nil once the slice is
// exhausted. Used to simulate N session-limit errors followed by success.
type sequentialSink struct {
	errs []error
	call int
}

func (s *sequentialSink) Handle(_ context.Context, _ MentionEvent) error {
	i := s.call
	s.call++
	if i < len(s.errs) {
		return s.errs[i]
	}
	return nil
}

// TestInReviewCIRunner_SkipsWhenWarningPostedAt verifies that a thread whose
// warning_posted_at is set receives no synthetic ci.pass injection (#516 G1).
func TestInReviewCIRunner_SkipsWhenWarningPostedAt(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})
	r.WithQuotaReader(&fakeQuotaReader{
		state: QuotaState{WarningPostedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Empty(t, sink.events, "warning_posted_at set: no injection expected")
}

// TestInReviewCIRunner_InjectsWhenWarningPostedAtCleared verifies that once
// warning_posted_at is zero (window rolled / reset) injection resumes (#516 G3).
func TestInReviewCIRunner_InjectsWhenWarningPostedAtCleared(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})
	r.WithQuotaReader(&fakeQuotaReader{
		state: QuotaState{WarningPostedAt: time.Time{}}, // cleared
	})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.Len(t, sink.events, 1, "warning_posted_at cleared: injection expected")
}

// TestInReviewCIRunner_BackoffAfterConsecutiveSessionLimits verifies that after
// inReviewCISessionLimitBackoffThreshold consecutive session-limit errors the
// runner stops calling sink.Handle (#516 G2).
func TestInReviewCIRunner_BackoffAfterConsecutiveSessionLimits(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}

	// Build a sink that returns ErrPoolSessionLimit on every call.
	slSink := &sequentialSink{}
	for i := 0; i < inReviewCISessionLimitBackoffThreshold; i++ {
		slSink.errs = append(slSink.errs, ErrPoolSessionLimit)
	}

	fakeNow := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := newCITestRunner(t, srv, slSink, map[string][]int{thread.String(): {1}})
	r.now = func() time.Time { return fakeNow }

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	// First (N-1) calls: session limit propagated, back-off not yet triggered.
	for i := 0; i < inReviewCISessionLimitBackoffThreshold-1; i++ {
		err := r.Dispatch(context.Background(), item)
		assert.ErrorIs(t, err, ErrPoolSessionLimit, "call %d: session limit should propagate", i+1)
	}

	// Nth call: triggers back-off.
	err := r.Dispatch(context.Background(), item)
	assert.ErrorIs(t, err, ErrPoolSessionLimit, "Nth call: session limit triggers back-off")

	// (N+1)th call: back-off is active — skip with no error, sink not called.
	goodSink := &fakeSink{}
	r.sink = goodSink
	err = r.Dispatch(context.Background(), item)
	require.NoError(t, err, "back-off active: Dispatch must return nil")
	assert.Empty(t, goodSink.events, "back-off active: sink.Handle must not be called")
}

// TestInReviewCIRunner_BackoffResumesAfterDuration verifies that injection
// resumes automatically once the back-off deadline passes (#516 G3).
func TestInReviewCIRunner_BackoffResumesAfterDuration(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}

	slSink := &sequentialSink{}
	for i := 0; i < inReviewCISessionLimitBackoffThreshold; i++ {
		slSink.errs = append(slSink.errs, ErrPoolSessionLimit)
	}

	fakeNow := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := newCITestRunner(t, srv, slSink, map[string][]int{thread.String(): {1}})
	r.now = func() time.Time { return fakeNow }

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	// Trigger back-off.
	for i := 0; i < inReviewCISessionLimitBackoffThreshold; i++ {
		_ = r.Dispatch(context.Background(), item)
	}

	// Advance time past the back-off duration.
	fakeNow = fakeNow.Add(inReviewCISessionLimitBackoffDuration + time.Second)

	// Swap to a good sink; injection should resume.
	goodSink := &fakeSink{}
	r.sink = goodSink

	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err, "after back-off expires, Dispatch must not error")
	assert.Len(t, goodSink.events, 1, "after back-off expires, injection must resume")
}

// TestInReviewCIRunner_SuccessResetsBackoffCounter verifies that a successful
// injection resets the consecutive counter, preventing early back-off on the
// next run of session limits (#516 G4 regression).
func TestInReviewCIRunner_SuccessResetsBackoffCounter(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}

	// Sequence: (N-1) session limits, 1 success, then (N-1) session limits again.
	// Back-off must NOT fire after the second run of (N-1) limits because the
	// success reset the counter.
	errs := make([]error, 0, 2*(inReviewCISessionLimitBackoffThreshold-1)+1)
	for i := 0; i < inReviewCISessionLimitBackoffThreshold-1; i++ {
		errs = append(errs, ErrPoolSessionLimit)
	}
	errs = append(errs, nil) // success — resets counter
	for i := 0; i < inReviewCISessionLimitBackoffThreshold-1; i++ {
		errs = append(errs, ErrPoolSessionLimit)
	}
	sink := &sequentialSink{errs: errs}

	fakeNow := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})
	r.now = func() time.Time { return fakeNow }

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	totalCalls := 2*(inReviewCISessionLimitBackoffThreshold-1) + 1
	for i := 0; i < totalCalls; i++ {
		_ = r.Dispatch(context.Background(), item)
	}

	// After the second batch of (N-1) session limits the counter is N-1, not N,
	// so back-off should NOT be active. Swapping the sink and calling once more
	// must produce an injection.
	goodSink := &fakeSink{}
	r.sink = goodSink
	err := r.Dispatch(context.Background(), item)
	require.NoError(t, err, "counter below threshold: back-off must not be active")
	assert.Len(t, goodSink.events, 1, "counter below threshold: injection must proceed")
}

// TestInReviewCIRunner_NormalOperationNoBackoff is the regression test: a
// normal CI-fail → ci.pass → success flow must not trigger any back-off (#516 G4).
func TestInReviewCIRunner_NormalOperationNoBackoff(t *testing.T) {
	srv := newInReviewCITestServer("open", "completed", "failure")
	defer srv.Close()

	sink := &fakeSink{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	r := newCITestRunner(t, srv, sink, map[string][]int{thread.String(): {1}})

	item := Item{
		ProjectItemID:  "item-1",
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
		Title:          "test issue",
	}

	// Multiple successful dispatches must never trigger back-off.
	for i := 0; i < inReviewCISessionLimitBackoffThreshold+2; i++ {
		err := r.Dispatch(context.Background(), item)
		require.NoError(t, err, "normal operation call %d must not error", i+1)
	}

	assert.Equal(t, inReviewCISessionLimitBackoffThreshold+2, len(sink.events),
		"all dispatches must inject when CI is failing and no session limits occur")

	// Verify back-off is NOT active.
	r.backoffMu.Lock()
	bs := r.backoffs[thread.String()]
	r.backoffMu.Unlock()
	assert.Zero(t, bs.consecutive, "consecutive counter must be zero after normal operation")
	assert.True(t, bs.until.IsZero(), "back-off deadline must be zero after normal operation")
}

// TestErrPoolSessionLimit_ErrorsIs verifies that ErrPoolSessionLimit can be
// unwrapped via errors.Is when wrapped with fmt.Errorf("#516 sentinel").
func TestErrPoolSessionLimit_ErrorsIs(t *testing.T) {
	wrapped := fmt.Errorf("outer: %w", ErrPoolSessionLimit)
	assert.True(t, errors.Is(wrapped, ErrPoolSessionLimit), "errors.Is must find ErrPoolSessionLimit in wrapped chain")

	doubleWrapped := fmt.Errorf("pool session limit owner/repo#42: %w", wrapped)
	assert.True(t, errors.Is(doubleWrapped, ErrPoolSessionLimit), "errors.Is must find sentinel in doubly-wrapped chain")
}
