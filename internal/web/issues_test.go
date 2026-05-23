package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/metrics"
)

// fakeIssuesStore lets the API tests exercise list/detail logic without
// spinning up a real SQLite file. Each method returns whatever the test
// seeded into the corresponding map/slice; missing keys are zero values.
type fakeIssuesStore struct {
	summaries []metrics.ThreadSummary
	threads   map[string]metrics.ThreadSummary      // key = thread_key
	events    map[string][]metrics.BotEvent         // key = thread_key
	itemIDs   map[string]string                     // key = issue_url
	prs       map[string][]metrics.IssuePR          // key = thread_key
	worktrees map[string][]metrics.IssueWorktreeRow // key = thread_key
	getErr    error
	listErr   error
	eventsErr error
	prsErr    error
	wtErr     error
}

func (f *fakeIssuesStore) ListThreadSummaries(_ context.Context, _ int) ([]metrics.ThreadSummary, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.summaries, nil
}

func (f *fakeIssuesStore) GetThreadSummary(_ context.Context, key string) (metrics.ThreadSummary, bool, error) {
	if f.getErr != nil {
		return metrics.ThreadSummary{}, false, f.getErr
	}
	t, ok := f.threads[key]
	return t, ok, nil
}

func (f *fakeIssuesStore) ListBotEvents(_ context.Context, key string, _ int) ([]metrics.BotEvent, error) {
	if f.eventsErr != nil {
		return nil, f.eventsErr
	}
	return f.events[key], nil
}

func (f *fakeIssuesStore) ItemIDForIssueURL(_ context.Context, issueURL string) (string, error) {
	if f.itemIDs != nil {
		if id, ok := f.itemIDs[issueURL]; ok {
			return id, nil
		}
	}
	return "", nil
}

func (f *fakeIssuesStore) ListIssuePRs(_ context.Context, key string) ([]metrics.IssuePR, error) {
	if f.prsErr != nil {
		return nil, f.prsErr
	}
	return f.prs[key], nil
}

func (f *fakeIssuesStore) ListIssueWorktrees(_ context.Context, key string, activeOnly bool) ([]metrics.IssueWorktreeRow, error) {
	if f.wtErr != nil {
		return nil, f.wtErr
	}
	rows := f.worktrees[key]
	if !activeOnly {
		return rows, nil
	}
	out := make([]metrics.IssueWorktreeRow, 0, len(rows))
	for _, r := range rows {
		if r.RemovedAt == "" {
			out = append(out, r)
		}
	}
	return out, nil
}

func newIssuesHandler(t *testing.T, api *IssuesAPI) http.Handler {
	t.Helper()
	return Routes(staticStub(), nil, nil, nil, api, nil)
}

// TestIssuesAPI_List_NilStore_EmptyArray covers the fresh-install case:
// the daemon has not yet written any bot_threads row, so Store is nil
// and we must serve `{"data": []}` rather than 500.
func TestIssuesAPI_List_NilStore_EmptyArray(t *testing.T) {
	h := newIssuesHandler(t, &IssuesAPI{Store: nil})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
}

// TestIssuesAPI_List_ParsesThreadKey verifies the API parses each
// "owner/repo#N" thread_key into structured owner/repo/number triples so
// the SPA does not have to re-parse it client-side.
func TestIssuesAPI_List_ParsesThreadKey(t *testing.T) {
	store := &fakeIssuesStore{
		summaries: []metrics.ThreadSummary{
			{
				ThreadKey:        "rengotaku/symphony#165",
				LastSeenStatus:   "in_progress",
				LastResponseAt:   "2026-05-18T10:00:00Z",
				TotalInputTokens: 1234,
			},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	got := body.Data[0]
	assert.Equal(t, "rengotaku", got.Owner)
	assert.Equal(t, "symphony", got.Repo)
	assert.Equal(t, 165, got.Number)
	assert.Equal(t, "in_progress", got.LastSeenStatus)
	assert.EqualValues(t, 1234, got.TotalInputTokens)
}

// TestIssuesAPI_List_SkipsMalformedThreadKey ensures a corrupt row (e.g.
// missing '#') is silently dropped rather than 500-ing the whole list —
// the rest of the rows must still render.
func TestIssuesAPI_List_SkipsMalformedThreadKey(t *testing.T) {
	store := &fakeIssuesStore{
		summaries: []metrics.ThreadSummary{
			{ThreadKey: "owner/repo#1"},
			{ThreadKey: "garbage"},
			{ThreadKey: "owner/repo#42"},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Len(t, body.Data, 2)
}

// TestIssuesAPI_Detail_NotFoundWithoutThreadOrWorktree mirrors the list
// behavior: if there is no bot_threads row AND no on-disk worktree, the
// handler must return 404 so the SPA can render "issue not tracked yet".
func TestIssuesAPI_Detail_NotFoundWithoutThreadOrWorktree(t *testing.T) {
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{},
		events:  map[string][]metrics.BotEvent{},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/o/r/42", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "NOT_FOUND")
}

// TestIssuesAPI_Detail_ReturnsTimelineForKnownThread joins the persisted
// summary and events into a single payload. We do not seed any on-disk
// worktree — the empty array is part of the contract.
func TestIssuesAPI_Detail_ReturnsTimelineForKnownThread(t *testing.T) {
	key := "owner/repo#7"
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{
			key: {
				ThreadKey:      key,
				LastSeenStatus: "Discussion",
				SessionID:      "sess-7",
			},
		},
		events: map[string][]metrics.BotEvent{
			key: {
				{ID: 2, Event: "bot.dispatch.replied", Actor: "bot", At: "2026-05-18T11:00:00Z"},
				{ID: 1, Event: "bot.dispatch.received", Actor: "user:alice", At: "2026-05-18T10:59:00Z"},
			},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/7", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "owner", detail.Summary.Owner)
	assert.Equal(t, "repo", detail.Summary.Repo)
	assert.Equal(t, 7, detail.Summary.Number)
	assert.Equal(t, "Discussion", detail.Summary.LastSeenStatus)
	assert.Equal(t, "sess-7", detail.Summary.SessionID)
	require.Len(t, detail.Events, 2)
	assert.Equal(t, "bot.dispatch.replied", detail.Events[0].Event)
	assert.Empty(t, detail.Worktrees)
}

// TestIssuesAPI_Detail_RejectsInvalidNumber catches a typo in the SPA
// link before we hit the DB. Anything that does not parse to a positive
// integer is a 400 INVALID_PARAM.
func TestIssuesAPI_Detail_RejectsInvalidNumber(t *testing.T) {
	h := newIssuesHandler(t, &IssuesAPI{Store: &fakeIssuesStore{}})

	cases := []string{
		"/api/issues/o/r/abc",
		"/api/issues/o/r/0",
		"/api/issues/o/r/-1",
	}
	for _, path := range cases {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

// TestIssuesAPI_List_ExposePRNumber verifies that pr_number and the
// backend-assembled pr_url are included in the list response, so the
// SPA never has to construct the URL itself.
func TestIssuesAPI_List_ExposePRNumber(t *testing.T) {
	store := &fakeIssuesStore{
		summaries: []metrics.ThreadSummary{
			{ThreadKey: "owner/repo#7", PRNumber: 42},
			{ThreadKey: "owner/repo#8", PRNumber: 0},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)

	withPR := body.Data[0]
	assert.Equal(t, 42, withPR.PRNumber)
	assert.Equal(t, "https://github.com/owner/repo/pull/42", withPR.PRURL)

	noPR := body.Data[1]
	assert.Equal(t, 0, noPR.PRNumber)
	assert.Equal(t, "", noPR.PRURL)
}

// TestIssuesAPI_Detail_ExposePRNumber verifies that pr_number and pr_url
// are included in the detail response for both the PR-created and
// PR-not-yet-created cases.
func TestIssuesAPI_Detail_ExposePRNumber(t *testing.T) {
	cases := []struct {
		name     string
		prNumber int
		wantURL  string
	}{
		{"pr created", 99, "https://github.com/owner/repo/pull/99"},
		{"no pr yet", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := "owner/repo#5"
			store := &fakeIssuesStore{
				threads: map[string]metrics.ThreadSummary{
					key: {ThreadKey: key, PRNumber: tc.prNumber},
				},
				events: map[string][]metrics.BotEvent{},
			}
			h := newIssuesHandler(t, &IssuesAPI{Store: store})

			req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/5", http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
			var detail IssueDetail
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
			assert.Equal(t, tc.prNumber, detail.Summary.PRNumber)
			assert.Equal(t, tc.wantURL, detail.Summary.PRURL)
		})
	}
}

// TestParseIssueThreadKey covers the small parser inline — the API
// silently drops malformed rows from list, but the unit test pins the
// exact accept/reject set so future edits do not loosen the contract.
func TestParseIssueThreadKey(t *testing.T) {
	cases := []struct {
		in     string
		want   bool
		owner  string
		repo   string
		number int
	}{
		{in: "owner/repo#1", want: true, owner: "owner", repo: "repo", number: 1},
		{in: "rengotaku/symphony#165", want: true, owner: "rengotaku", repo: "symphony", number: 165},
		{in: "no-hash", want: false},
		{in: "missing-slash#1", want: false},
		{in: "owner/repo#0", want: false},
		{in: "owner/repo#-5", want: false},
		{in: "owner/repo#abc", want: false},
		{in: "/repo#1", want: false},
		{in: "owner/#1", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			owner, repo, num, ok := parseIssueThreadKey(tc.in)
			assert.Equal(t, tc.want, ok)
			if tc.want {
				assert.Equal(t, tc.owner, owner)
				assert.Equal(t, tc.repo, repo)
				assert.Equal(t, tc.number, num)
			}
		})
	}
}
