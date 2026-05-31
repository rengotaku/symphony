package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewParentIssueLabelChecker_NilOnEmptyArgs verifies the constructor
// returns nil (which the dispatcher treats as "detection disabled") when the
// label is empty or no HTTP client is available.
func TestNewParentIssueLabelChecker_NilOnEmptyArgs(t *testing.T) {
	assert.Nil(t, NewParentIssueLabelChecker("", http.DefaultClient),
		"empty label must disable detection")
	assert.Nil(t, NewParentIssueLabelChecker("parent-issue", nil),
		"nil http client must disable detection")
}

// TestParentIssueChecker_LabelPresent verifies that an issue carrying the
// configured label is classified as a parent issue without querying sub-issues.
func TestParentIssueChecker_LabelPresent(t *testing.T) {
	var subIssuesHit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42/labels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"name":"bug"},{"name":"parent-issue"}]`))
		case r.URL.Path == "/repos/o/r/issues/42/sub_issues":
			subIssuesHit.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	got := c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.True(t, got, "label present must return true")
	assert.False(t, subIssuesHit.Load(), "sub-issues must not be queried when label is found")
}

// TestParentIssueChecker_LabelAbsentSubIssuePresent verifies that an issue
// without the label is still classified as a parent issue when sub-issues exist.
func TestParentIssueChecker_LabelAbsentSubIssuePresent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42/labels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"name":"bug"}]`))
		case r.URL.Path == "/repos/o/r/issues/42/sub_issues":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"number":43,"title":"child"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	got := c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.True(t, got, "sub-issue present must return true even without label")
}

// TestParentIssueChecker_NeitherLabelNorSubIssue verifies the negative case:
// an ordinary issue without the label and without sub-issues is not a parent.
func TestParentIssueChecker_NeitherLabelNorSubIssue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42/labels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"name":"bug"}]`))
		case r.URL.Path == "/repos/o/r/issues/42/sub_issues":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	got := c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.False(t, got, "no label, no sub-issues → not a parent issue")
}

// TestParentIssueChecker_SubIssueEndpoint404 verifies that a 404 from the
// sub-issues endpoint is treated as "no sub-issues" (feature unavailable),
// not as an error.
func TestParentIssueChecker_SubIssueEndpoint404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42/labels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/repos/o/r/issues/42/sub_issues":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	got := c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.False(t, got, "404 on sub-issues must degrade to false, not an error")
}

// TestParentIssueChecker_CachesResult verifies a hit is cached so repeated
// mentions on the same thread within the TTL cost at most two API calls
// (labels + sub-issues on the first check) rather than re-fetching on every
// mention.
func TestParentIssueChecker_CachesResult(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case r.URL.Path == "/repos/o/r/issues/42/labels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"name":"parent-issue"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	thread := ThreadKey{NameWithOwner: "o/r", Number: 42}
	assert.True(t, c.IsParentIssue(context.Background(), thread))
	assert.True(t, c.IsParentIssue(context.Background(), thread))
	assert.True(t, c.IsParentIssue(context.Background(), thread))
	assert.Equal(t, int32(1), hits.Load(),
		"three IsParentIssue calls on the same thread must hit the API once")
}

// TestParentIssueChecker_CacheExpiresAfterTTL verifies the cache is invalidated
// after parentIssueLabelTTL and the checker re-fetches from GitHub.
func TestParentIssueChecker_CacheExpiresAfterTTL(t *testing.T) {
	var hits atomic.Int32
	var hasLabel atomic.Bool
	hasLabel.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		if hasLabel.Load() {
			_, _ = w.Write([]byte(`[{"name":"parent-issue"}]`))
		} else {
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)
	c.now = func() time.Time { return now }

	thread := ThreadKey{NameWithOwner: "o/r", Number: 42}
	assert.True(t, c.IsParentIssue(context.Background(), thread))
	hasLabel.Store(false)
	assert.True(t, c.IsParentIssue(context.Background(), thread),
		"cached true must serve while TTL has not elapsed")
	// Advance past the TTL — fresh fetch reflects the label removal.
	now = now.Add(parentIssueLabelTTL + time.Second)
	// After label removal, no label and (fake) no sub-issues → false.
	// We need to also mock sub_issues endpoint for after-TTL fetch.
	// The server currently returns `[]` for any non-labels path, so this works.
	assert.False(t, c.IsParentIssue(context.Background(), thread),
		"after TTL the checker must refetch and see the label removal")
}

// TestParentIssueChecker_FetchError verifies that a transient REST failure is
// logged-and-degraded to false rather than panicking or returning an error.
func TestParentIssueChecker_FetchError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	got := c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.False(t, got, "fetch error must degrade to false (not panic)")
}

// TestParentIssueChecker_RejectsEmptyThread guards against malformed
// ThreadKey values — these must short-circuit to false without hitting the
// network.
func TestParentIssueChecker_RejectsEmptyThread(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("must not hit the server for malformed ThreadKey")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewParentIssueLabelChecker("parent-issue", srv.Client()).(*labelParentIssueChecker)
	c.withBaseURL(srv.URL)

	require.False(t, c.IsParentIssue(context.Background(), ThreadKey{Number: 7}),
		"missing NameWithOwner must short-circuit")
	require.False(t, c.IsParentIssue(context.Background(), ThreadKey{NameWithOwner: "o/r"}),
		"zero Number must short-circuit")
}
