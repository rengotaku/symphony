package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/contextdoc"
)

// sweepTestItem builds a minimal Item for sweep tests.
func sweepTestItem(owner, repo string, number int) Item {
	return Item{
		ProjectItemID:  "ITEM-1",
		Thread:         ThreadKey{NameWithOwner: owner + "/" + repo, Number: number},
		StatusOptionID: "status-backlog",
	}
}

// newFakeGHServerForSweep creates an httptest.Server that serves one
// top-level issue (number) with no sub-issues.
func newFakeGHServerForSweep(t *testing.T, number int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, fmt.Sprintf("/issues/%d", number)):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": number,
				"title":  "Parent issue",
				"body":   "body",
				"state":  "open",
			})
		case strings.Contains(r.URL.Path, "/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
}

// TestContextDocSweeper_GeneratesDocsForMissingItems verifies that Sweep
// calls SyncFromGitHub for items that do not yet have an _index.md and
// creates the file on disk.
func TestContextDocSweeper_GeneratesDocsForMissingItems(t *testing.T) {
	ghServer := newFakeGHServerForSweep(t, 42)
	defer ghServer.Close()

	home := t.TempDir()
	hc := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	items := []Item{sweepTestItem("owner", "repo", 42)}
	report := s.Sweep(context.Background(), items)

	assert.Equal(t, 1, report.Checked)
	assert.Equal(t, 1, report.Generated)
	assert.Equal(t, 0, report.Skipped)
	assert.Equal(t, 0, report.Failed)

	assert.True(t, contextdoc.IndexExists(home, "owner", "repo", 42),
		"_index.md must exist after Sweep")
}

// TestContextDocSweeper_SkipsItemsWithExistingDocs verifies that Sweep
// does not call GitHub when _index.md already exists for the item's number.
func TestContextDocSweeper_SkipsItemsWithExistingDocs(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, contextdoc.WriteIndex(home, "owner", "repo", 5, []byte("EXISTING")))

	// The HTTP client returns errors for all requests to confirm no API call
	// is made when docs already exist.
	hc := &http.Client{Transport: errorTransport{}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	items := []Item{sweepTestItem("owner", "repo", 5)}
	report := s.Sweep(context.Background(), items)

	assert.Equal(t, 0, report.Checked, "should skip without API call")
	assert.Equal(t, 0, report.Generated)
	assert.Equal(t, 1, report.Skipped)
	assert.Equal(t, 0, report.Failed)

	// Docs must remain unchanged.
	got, err := os.ReadFile(filepath.Join(contextdoc.Dir(home, "owner", "repo", 5), "_index.md"))
	require.NoError(t, err)
	assert.Equal(t, "EXISTING", string(got))
}

// TestContextDocSweeper_SkipsConfirmedItems verifies that items already in the
// in-process confirmed cache are skipped without any filesystem or API calls.
func TestContextDocSweeper_SkipsConfirmedItems(t *testing.T) {
	home := t.TempDir()
	hc := &http.Client{Transport: errorTransport{}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	// Pre-mark as confirmed.
	key := "owner/repo#7"
	s.confirmed[key] = true

	items := []Item{sweepTestItem("owner", "repo", 7)}
	report := s.Sweep(context.Background(), items)

	assert.Equal(t, 0, report.Checked)
	assert.Equal(t, 0, report.Generated)
	assert.Equal(t, 1, report.Skipped)
	assert.Equal(t, 0, report.Failed)
}

// TestContextDocSweeper_MarksConfirmedAfterGeneration verifies that once docs
// are generated for an item it is added to the confirmed cache so subsequent
// sweep calls skip it without making API calls.
func TestContextDocSweeper_MarksConfirmedAfterGeneration(t *testing.T) {
	ghServer := newFakeGHServerForSweep(t, 99)
	defer ghServer.Close()

	home := t.TempDir()
	hc := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	items := []Item{sweepTestItem("owner", "repo", 99)}

	// First sweep — generates docs.
	r1 := s.Sweep(context.Background(), items)
	assert.Equal(t, 1, r1.Generated)

	// Swap transport to error so any API call will be noticed.
	s.hc = &http.Client{Transport: errorTransport{}}

	// Second sweep — must use confirmed cache, make no API call.
	r2 := s.Sweep(context.Background(), items)
	assert.Equal(t, 0, r2.Checked, "second sweep must rely on confirmed cache")
	assert.Equal(t, 1, r2.Skipped)
}

// TestContextDocSweeper_APIErrorCountedAsFailed verifies that a GitHub API
// error is recorded in report.Failed and does not panic or block other items.
func TestContextDocSweeper_APIErrorCountedAsFailed(t *testing.T) {
	home := t.TempDir()
	hc := &http.Client{Transport: errorTransport{}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	items := []Item{sweepTestItem("owner", "repo", 13)}
	report := s.Sweep(context.Background(), items)

	assert.Equal(t, 1, report.Checked)
	assert.Equal(t, 0, report.Generated)
	assert.Equal(t, 1, report.Failed)
}

// TestContextDocSweeper_InvalidNameWithOwner verifies that items with a
// malformed NameWithOwner are counted as Skipped without error.
func TestContextDocSweeper_InvalidNameWithOwner(t *testing.T) {
	home := t.TempDir()
	hc := &http.Client{Transport: errorTransport{}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	items := []Item{{
		ProjectItemID:  "BAD",
		Thread:         ThreadKey{NameWithOwner: "no-slash", Number: 1},
		StatusOptionID: "s",
	}}
	report := s.Sweep(context.Background(), items)

	assert.Equal(t, 0, report.Checked)
	assert.Equal(t, 1, report.Skipped)
	assert.Equal(t, 0, report.Failed)
}

// TestContextDocSweeper_EmptyItemsIsNoOp verifies that Sweep on an empty
// slice returns a zero report without any I/O.
func TestContextDocSweeper_EmptyItemsIsNoOp(t *testing.T) {
	home := t.TempDir()
	s := &ContextDocSweeper{hc: &http.Client{}, home: home, confirmed: make(map[string]bool)}
	report := s.Sweep(context.Background(), nil)
	assert.Equal(t, SweepContextDocReport{}, report)
}

// TestPollerTickContextDocSweep_GeneratesMissingDocs verifies that
// tickContextDocSweep reads items from the project item store and generates
// context docs for items that do not have them yet.
func TestPollerTickContextDocSweep_GeneratesMissingDocs(t *testing.T) {
	ghServer := newFakeGHServerForSweep(t, 55)
	defer ghServer.Close()

	home := t.TempDir()
	hc := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	sweeper := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	store := newInMemoryProjectItemStore()
	item := sweepTestItem("owner", "repo", 55)
	item.StatusOptionID = config.StatusBacklog
	require.NoError(t, store.Upsert(context.Background(), []Item{item}))

	p := &Poller{
		cfg:               clarifyTestConfig(),
		projectItems:      store,
		contextDocSweeper: sweeper,
	}

	p.tickContextDocSweep(context.Background())

	assert.True(t, contextdoc.IndexExists(home, "owner", "repo", 55),
		"tickContextDocSweep must generate _index.md for items without docs")
}

// TestPollerTickContextDocSweep_NoopWhenSweeperNil verifies that
// tickContextDocSweep is a safe no-op when the sweeper field is nil.
func TestPollerTickContextDocSweep_NoopWhenSweeperNil(t *testing.T) {
	store := newInMemoryProjectItemStore()
	p := &Poller{
		cfg:               clarifyTestConfig(),
		projectItems:      store,
		contextDocSweeper: nil,
	}
	// Must not panic.
	p.tickContextDocSweep(context.Background())
}

// TestPollerTickContextDocSweep_NoopWhenProjectItemsNil verifies that
// tickContextDocSweep is a safe no-op when projectItems is not wired.
func TestPollerTickContextDocSweep_NoopWhenProjectItemsNil(t *testing.T) {
	home := t.TempDir()
	sweeper := &ContextDocSweeper{
		hc:        &http.Client{Transport: errorTransport{}},
		home:      home,
		confirmed: make(map[string]bool),
	}
	p := &Poller{
		cfg:               clarifyTestConfig(),
		projectItems:      nil,
		contextDocSweeper: sweeper,
	}
	// Must not panic.
	p.tickContextDocSweep(context.Background())
}

// TestContextDocSweeper_StopsOnRateLimit verifies that when a GitHub API
// rate-limit response is received, Sweep aborts the remaining items and
// records exactly one failure (the rate-limited item).
func TestContextDocSweeper_StopsOnRateLimit(t *testing.T) {
	requestCount := 0
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		// Always return 429 to simulate a rate limit.
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprintln(w, `{"message":"secondary rate limit"}`)
	}))
	defer ghServer.Close()

	home := t.TempDir()
	hc := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	s := &ContextDocSweeper{hc: hc, home: home, confirmed: make(map[string]bool)}

	// Two items — after the first rate-limit hit the second must be skipped.
	items := []Item{
		sweepTestItem("owner", "repo", 1),
		sweepTestItem("owner", "repo", 2),
	}
	report := s.Sweep(context.Background(), items)

	// Only the first item is counted — the loop breaks before reaching item 2.
	assert.Equal(t, 1, report.Checked, "only the first item should be attempted")
	assert.Equal(t, 1, report.Failed)
	assert.Equal(t, 0, report.Generated)
	assert.Equal(t, 0, report.Skipped)

	// The server must receive at most one request — subsequent items are not tried.
	assert.Equal(t, 1, requestCount, "Sweep must stop making API calls after rate limit")
}

// errorTransport is an http.RoundTripper that always returns an error — used
// to assert that no HTTP calls are made in tests that should be pure no-ops.
type errorTransport struct{}

func (errorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, assert.AnError
}
