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

// TestNewCommandBoardLabelChecker_NilOnEmptyArgs verifies the constructor
// returns nil (which the dispatcher treats as "label detection disabled")
// when the operator left the label name empty or no HTTP client is
// available. The dispatcher's nil-check stays single-line because of this.
func TestNewCommandBoardLabelChecker_NilOnEmptyArgs(t *testing.T) {
	assert.Nil(t, NewCommandBoardLabelChecker("", http.DefaultClient),
		"empty label must disable detection")
	assert.Nil(t, NewCommandBoardLabelChecker("claude-command-board", nil),
		"nil http client must disable detection")
}

// TestLabelChecker_LabelPresent verifies that the checker reports true when
// the configured label name appears in the GitHub /labels response. This is
// the #346 happy path: an issue created from the claude-command-board.md
// template carries the label, so newly-created command-board issues are
// honoured automatically without env updates.
func TestLabelChecker_LabelPresent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/repos/o/r/issues/42/labels", r.URL.Path,
			"checker must hit the issues labels endpoint")
		assert.Equal(t, "application/vnd.github+json", r.Header.Get("Accept"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"bug"},{"name":"claude-command-board"}]`))
	}))
	defer srv.Close()

	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)

	got := c.IsCommandBoard(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.True(t, got, "checker must report true when label is present")
}

// TestLabelChecker_LabelAbsent verifies the negative case — an issue with
// labels but not the configured one is NOT classified as a command-board.
// Regression guard for over-blocking.
func TestLabelChecker_LabelAbsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"bug"},{"name":"enhancement"}]`))
	}))
	defer srv.Close()

	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)

	got := c.IsCommandBoard(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.False(t, got, "checker must report false when label is absent")
}

// TestLabelChecker_CachesResult verifies a hit is cached so repeated mentions
// on the same thread within the TTL cost zero API calls. Without the cache,
// every mention would hit GitHub — wasteful on the very issues the operator
// has already vetted as command-board.
func TestLabelChecker_CachesResult(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"name":"claude-command-board"}]`))
	}))
	defer srv.Close()

	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)

	thread := ThreadKey{NameWithOwner: "o/r", Number: 42}
	assert.True(t, c.IsCommandBoard(context.Background(), thread))
	assert.True(t, c.IsCommandBoard(context.Background(), thread))
	assert.True(t, c.IsCommandBoard(context.Background(), thread))
	assert.Equal(t, int32(1), hits.Load(),
		"three IsCommandBoard calls on the same thread must hit the API once")
}

// TestLabelChecker_CacheExpiresAfterTTL verifies an operator who removes the
// label can recover within commandBoardLabelTTL by faking the clock.
func TestLabelChecker_CacheExpiresAfterTTL(t *testing.T) {
	var hits atomic.Int32
	var present atomic.Bool
	present.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		if present.Load() {
			_, _ = w.Write([]byte(`[{"name":"claude-command-board"}]`))
		} else {
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)
	c.now = func() time.Time { return now }

	thread := ThreadKey{NameWithOwner: "o/r", Number: 42}
	assert.True(t, c.IsCommandBoard(context.Background(), thread))
	// Operator removes the label; cache still serves the old true within TTL.
	present.Store(false)
	assert.True(t, c.IsCommandBoard(context.Background(), thread),
		"cached value must serve while TTL has not elapsed")
	// Advance past the TTL — fresh fetch reflects the operator's change.
	now = now.Add(commandBoardLabelTTL + time.Second)
	assert.False(t, c.IsCommandBoard(context.Background(), thread),
		"after TTL the checker must refetch and see the label removal")
	assert.Equal(t, int32(2), hits.Load(), "exactly two REST calls expected (initial + post-TTL)")
}

// TestLabelChecker_FetchError verifies that a transient REST failure is
// logged-and-degraded to false rather than panicking. The dispatcher's static
// env-numbers list still covers the operator-known issues even if labels are
// transiently unreachable.
func TestLabelChecker_FetchError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)

	got := c.IsCommandBoard(context.Background(), ThreadKey{NameWithOwner: "o/r", Number: 42})
	assert.False(t, got, "fetch error must degrade to false (not panic)")
}

// TestLabelChecker_RejectsEmptyThread guards the validator against malformed
// ThreadKey values (empty NameWithOwner or zero Number) — these must short-
// circuit to false without hitting the network.
func TestLabelChecker_RejectsEmptyThread(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("must not hit the server for malformed ThreadKey")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewCommandBoardLabelChecker("claude-command-board", srv.Client()).(*labelCommandBoardChecker)
	c.withBaseURL(srv.URL)

	require.False(t, c.IsCommandBoard(context.Background(), ThreadKey{Number: 7}),
		"missing NameWithOwner must short-circuit")
	require.False(t, c.IsCommandBoard(context.Background(), ThreadKey{NameWithOwner: "o/r"}),
		"zero Number must short-circuit")
}
