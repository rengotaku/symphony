package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
