package bot

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssueContextFetcher_FetchIssueBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/repos/owner/repo/issues/12", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"body":"## context\nbody text"}`)
	}))
	defer srv.Close()

	f := NewIssueContextFetcher(srv.Client()).withBaseURL(srv.URL)
	body, err := f.FetchIssueBody(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 12})
	require.NoError(t, err)
	assert.Equal(t, "## context\nbody text", body)
}

func TestIssueContextFetcher_FetchRecentComments_CapsCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Return 5 comments; fetcher should keep only the last 3.
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
            {"id":1,"body":"one","created_at":"2026-01-01T00:00:00Z"},
            {"id":2,"body":"two","created_at":"2026-01-02T00:00:00Z"},
            {"id":3,"body":"three","created_at":"2026-01-03T00:00:00Z"},
            {"id":4,"body":"four","created_at":"2026-01-04T00:00:00Z"},
            {"id":5,"body":"five","created_at":"2026-01-05T00:00:00Z"}
        ]`)
	}))
	defer srv.Close()

	f := NewIssueContextFetcher(srv.Client()).withBaseURL(srv.URL)
	comments, err := f.FetchRecentComments(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, 3)
	require.NoError(t, err)
	require.Len(t, comments, 3)
	assert.Equal(t, int64(3), comments[0].ID, "oldest of the kept window")
	assert.Equal(t, int64(5), comments[2].ID, "newest of the kept window")
	assert.True(t, comments[2].CreatedAt.Equal(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)))
}

func TestIssueContextFetcher_FetchIssueBody_PropagatesNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer srv.Close()

	f := NewIssueContextFetcher(srv.Client()).withBaseURL(srv.URL)
	_, err := f.FetchIssueBody(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 99})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}
