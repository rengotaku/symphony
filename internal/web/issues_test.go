package web

import (
	"context"
	"encoding/json"
	"fmt"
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
	summaries   []metrics.ThreadSummary
	threads     map[string]metrics.ThreadSummary      // key = thread_key
	events      map[string][]metrics.BotEvent         // key = thread_key
	itemIDs     map[string]string                     // key = issue_url
	prs         map[string][]metrics.IssuePR          // key = thread_key
	worktrees   map[string][]metrics.IssueWorktreeRow // key = thread_key
	botSessions map[string]map[string]string          // key = thread_key → (worktree_path → session_id)
	getErr      error
	listErr     error
	eventsErr   error
	prsErr      error
	wtErr       error
	sessionsErr error
}

func (f *fakeIssuesStore) ListThreadSummaries(_ context.Context, limit, offset int) ([]metrics.ThreadSummary, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	all := f.summaries
	if offset >= len(all) {
		return []metrics.ThreadSummary{}, nil
	}
	all = all[offset:]
	if limit > 0 && limit < len(all) {
		all = all[:limit]
	}
	return all, nil
}

func (f *fakeIssuesStore) CountThreadSummaries(_ context.Context) (int64, error) {
	if f.listErr != nil {
		return 0, f.listErr
	}
	return int64(len(f.summaries)), nil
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

func (f *fakeIssuesStore) ListLatestIssuePRsByThreadKeys(_ context.Context, keys []string) (map[string]metrics.IssuePR, error) {
	out := map[string]metrics.IssuePR{}
	for _, key := range keys {
		var best metrics.IssuePR
		for _, p := range f.prs[key] {
			if p.PRNumber > best.PRNumber {
				best = p
			}
		}
		if best.PRNumber > 0 {
			out[key] = best
		}
	}
	return out, nil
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

func (f *fakeIssuesStore) ListBotSessionsByThread(_ context.Context, key string) (map[string]string, error) {
	if f.sessionsErr != nil {
		return nil, f.sessionsErr
	}
	if f.botSessions != nil {
		if m, ok := f.botSessions[key]; ok {
			return m, nil
		}
	}
	return map[string]string{}, nil
}

func newIssuesHandler(t *testing.T, api *IssuesAPI) http.Handler {
	t.Helper()
	return Routes(staticStub(), nil, nil, nil, api, nil, nil, nil, nil, nil, nil, nil, nil, nil)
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
// backend-assembled pr_url are sourced from bot_issue_prs (not
// bot_threads.pr_number which is never reliably written), so the SPA
// always sees the correct value after a PR is created.
func TestIssuesAPI_List_ExposePRNumber(t *testing.T) {
	store := &fakeIssuesStore{
		summaries: []metrics.ThreadSummary{
			{ThreadKey: "owner/repo#7"},
			{ThreadKey: "owner/repo#8"},
		},
		prs: map[string][]metrics.IssuePR{
			"owner/repo#7": {
				{ThreadKey: "owner/repo#7", PRNumber: 42, PRURL: "https://github.com/owner/repo/pull/42"},
			},
			// owner/repo#8 has no PR row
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
// are sourced from bot_issue_prs (not bot_threads.pr_number which is never
// reliably written) for both the PR-created and PR-not-yet-created cases.
func TestIssuesAPI_Detail_ExposePRNumber(t *testing.T) {
	key := "owner/repo#5"

	t.Run("pr created", func(t *testing.T) {
		store := &fakeIssuesStore{
			threads: map[string]metrics.ThreadSummary{
				key: {ThreadKey: key},
			},
			events: map[string][]metrics.BotEvent{},
			prs: map[string][]metrics.IssuePR{
				key: {{ThreadKey: key, PRNumber: 99, PRURL: "https://github.com/owner/repo/pull/99"}},
			},
		}
		h := newIssuesHandler(t, &IssuesAPI{Store: store})

		req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/5", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
		var detail IssueDetail
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
		assert.Equal(t, 99, detail.Summary.PRNumber)
		assert.Equal(t, "https://github.com/owner/repo/pull/99", detail.Summary.PRURL)
	})

	t.Run("no pr yet", func(t *testing.T) {
		store := &fakeIssuesStore{
			threads: map[string]metrics.ThreadSummary{
				key: {ThreadKey: key},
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
		assert.Equal(t, 0, detail.Summary.PRNumber)
		assert.Equal(t, "", detail.Summary.PRURL)
	})

	t.Run("pr created but bot_threads.pr_number is 0", func(t *testing.T) {
		// bot_threads.pr_number is always 0 in practice; summary must still show
		// the correct value from bot_issue_prs.
		store := &fakeIssuesStore{
			threads: map[string]metrics.ThreadSummary{
				key: {ThreadKey: key}, // PRNumber intentionally 0
			},
			events: map[string][]metrics.BotEvent{},
			prs: map[string][]metrics.IssuePR{
				key: {{ThreadKey: key, PRNumber: 529, PRURL: "https://github.com/owner/repo/pull/529"}},
			},
		}
		h := newIssuesHandler(t, &IssuesAPI{Store: store})

		req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/5", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
		var detail IssueDetail
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
		assert.Equal(t, 529, detail.Summary.PRNumber)
		assert.Equal(t, "https://github.com/owner/repo/pull/529", detail.Summary.PRURL)
	})
}

// TestIssuesAPI_List_Pagination_Meta verifies that the list response includes
// a meta object with total, page, and limit fields.
func TestIssuesAPI_List_Pagination_Meta(t *testing.T) {
	store := &fakeIssuesStore{
		summaries: []metrics.ThreadSummary{
			{ThreadKey: "owner/repo#1"},
			{ThreadKey: "owner/repo#2"},
			{ThreadKey: "owner/repo#3"},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
		Meta struct {
			Total int64 `json:"total"`
			Page  int   `json:"page"`
			Limit int   `json:"limit"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.EqualValues(t, 3, body.Meta.Total)
	assert.Equal(t, 1, body.Meta.Page)
	assert.Equal(t, defaultIssueListLimit, body.Meta.Limit)
}

// TestIssuesAPI_List_Pagination_PageParam verifies page= offsets into the store.
func TestIssuesAPI_List_Pagination_PageParam(t *testing.T) {
	summaries := make([]metrics.ThreadSummary, 5)
	for i := range summaries {
		summaries[i] = metrics.ThreadSummary{ThreadKey: fmt.Sprintf("owner/repo#%d", i+1)}
	}
	store := &fakeIssuesStore{summaries: summaries}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues?page=2&limit=2", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
		Meta struct {
			Total int64 `json:"total"`
			Page  int   `json:"page"`
			Limit int   `json:"limit"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Len(t, body.Data, 2)
	assert.Equal(t, 3, body.Data[0].Number) // offset=2 → items 3,4
	assert.Equal(t, 4, body.Data[1].Number)
	assert.Equal(t, 2, body.Meta.Page)
	assert.Equal(t, 2, body.Meta.Limit)
	assert.EqualValues(t, 5, body.Meta.Total)
}

// TestIssuesAPI_List_NilStore_MetaIncluded verifies the nil-store path also
// returns a well-formed meta object so the SPA can render pagination UI.
func TestIssuesAPI_List_NilStore_MetaIncluded(t *testing.T) {
	h := newIssuesHandler(t, &IssuesAPI{Store: nil})

	req := httptest.NewRequest(http.MethodGet, "/api/issues", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Data []IssueSummary `json:"data"`
		Meta struct {
			Total int64 `json:"total"`
			Page  int   `json:"page"`
			Limit int   `json:"limit"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Empty(t, body.Data)
	assert.EqualValues(t, 0, body.Meta.Total)
	assert.Equal(t, 1, body.Meta.Page)
}

// TestIssuesAPI_Detail_EventsTruncated checks that when more than events_limit
// events exist, the response sets meta.events_truncated = true and returns only
// events_limit rows.
func TestIssuesAPI_Detail_EventsTruncated(t *testing.T) {
	key := "owner/repo#9"
	evs := make([]metrics.BotEvent, 25)
	for i := range evs {
		evs[i] = metrics.BotEvent{ID: int64(i + 1), Event: "bot.ping", Actor: "bot", At: "2026-05-18T10:00:00Z"}
	}
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{key: {ThreadKey: key}},
		events:  map[string][]metrics.BotEvent{key: evs},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/9", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Len(t, detail.Events, defaultIssueEventLimit, "should return only the default limit")
	assert.True(t, detail.Meta.EventsTruncated, "meta.events_truncated should be true")
}

// TestIssuesAPI_Detail_EventsNotTruncated checks that when events fit within
// the limit, meta.events_truncated is false.
func TestIssuesAPI_Detail_EventsNotTruncated(t *testing.T) {
	key := "owner/repo#10"
	evs := []metrics.BotEvent{
		{ID: 1, Event: "bot.ping", Actor: "bot", At: "2026-05-18T10:00:00Z"},
		{ID: 2, Event: "bot.ping", Actor: "bot", At: "2026-05-18T10:01:00Z"},
	}
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{key: {ThreadKey: key}},
		events:  map[string][]metrics.BotEvent{key: evs},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/10", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Len(t, detail.Events, 2)
	assert.False(t, detail.Meta.EventsTruncated)
}

// TestIssuesAPI_Detail_EventsLimitQueryParam verifies that events_limit=N
// overrides the default, allowing all-events pages to fetch more.
func TestIssuesAPI_Detail_EventsLimitQueryParam(t *testing.T) {
	key := "owner/repo#11"
	evs := make([]metrics.BotEvent, 30)
	for i := range evs {
		evs[i] = metrics.BotEvent{ID: int64(i + 1), Event: "bot.ping", Actor: "bot", At: "2026-05-18T10:00:00Z"}
	}
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{key: {ThreadKey: key}},
		events:  map[string][]metrics.BotEvent{key: evs},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/11?events_limit=30", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Len(t, detail.Events, 30)
	assert.False(t, detail.Meta.EventsTruncated)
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

// TestIssuesAPI_Detail_WorktreeSessionID verifies that each worktree row in
// the detail response includes the session_id from bot_sessions, and that
// worktrees without a matching bot_sessions row return an empty string.
func TestIssuesAPI_Detail_WorktreeSessionID(t *testing.T) {
	key := "owner/repo#12"
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{
			key: {ThreadKey: key, SessionID: "latest-sess"},
		},
		events: map[string][]metrics.BotEvent{},
		worktrees: map[string][]metrics.IssueWorktreeRow{
			key: {
				{ThreadKey: key, Path: "/wt/a", Branch: "feat/issue-12-aaa", Head: "abc1234"},
				{ThreadKey: key, Path: "/wt/b", Branch: "feat/issue-12-bbb", Head: "def5678"},
			},
		},
		botSessions: map[string]map[string]string{
			key: {
				"/wt/a": "sess-aaa",
				// /wt/b is intentionally absent — simulates pre-migration worktree
			},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/12", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.Len(t, detail.Worktrees, 2)

	byPath := map[string]IssueWorktreeRow{}
	for _, wt := range detail.Worktrees {
		byPath[wt.Path] = wt
	}

	wtA := byPath["/wt/a"]
	assert.Equal(t, "sess-aaa", wtA.SessionID, "worktree /wt/a should carry its session_id")

	wtB := byPath["/wt/b"]
	assert.Equal(t, "", wtB.SessionID, "worktree /wt/b has no bot_sessions row; should be empty string")
}

// TestIssuesAPI_Detail_ArchivedWorktrees_WithParam verifies that ?archived=true
// causes the response to include soft-deleted (removed_at != "") worktrees, and
// that those rows carry a non-empty removed_at so the SPA can distinguish them.
func TestIssuesAPI_Detail_ArchivedWorktrees_WithParam(t *testing.T) {
	key := "owner/repo#13"
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{
			key: {ThreadKey: key},
		},
		events: map[string][]metrics.BotEvent{},
		worktrees: map[string][]metrics.IssueWorktreeRow{
			key: {
				{ThreadKey: key, Path: "/wt/active", Branch: "feat/issue-13-aaa", Head: "aaa1111", RemovedAt: ""},
				{ThreadKey: key, Path: "/wt/archived", Branch: "feat/issue-13-bbb", Head: "bbb2222", RemovedAt: "2026-05-01T00:00:00Z"},
			},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/13?archived=true", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.Len(t, detail.Worktrees, 2, "archived=true should return both active and archived rows")

	byPath := map[string]IssueWorktreeRow{}
	for _, wt := range detail.Worktrees {
		byPath[wt.Path] = wt
	}

	active := byPath["/wt/active"]
	assert.Equal(t, "", active.RemovedAt, "active row should have empty removed_at")

	archived := byPath["/wt/archived"]
	assert.Equal(t, "2026-05-01T00:00:00Z", archived.RemovedAt, "archived row should have non-empty removed_at")
}

// TestIssuesAPI_Detail_ArchivedWorktrees_WithoutParam verifies that without
// ?archived=true the default behavior is preserved — only active worktrees are
// returned, matching the pre-#500 contract.
func TestIssuesAPI_Detail_ArchivedWorktrees_WithoutParam(t *testing.T) {
	key := "owner/repo#14"
	store := &fakeIssuesStore{
		threads: map[string]metrics.ThreadSummary{
			key: {ThreadKey: key},
		},
		events: map[string][]metrics.BotEvent{},
		worktrees: map[string][]metrics.IssueWorktreeRow{
			key: {
				{ThreadKey: key, Path: "/wt/active", Branch: "feat/issue-14-aaa", Head: "aaa1111", RemovedAt: ""},
				{ThreadKey: key, Path: "/wt/archived", Branch: "feat/issue-14-bbb", Head: "bbb2222", RemovedAt: "2026-05-01T00:00:00Z"},
			},
		},
	}
	h := newIssuesHandler(t, &IssuesAPI{Store: store})

	req := httptest.NewRequest(http.MethodGet, "/api/issues/owner/repo/14", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	var detail IssueDetail
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.Len(t, detail.Worktrees, 1, "without archived=true only active rows should be returned")
	assert.Equal(t, "/wt/active", detail.Worktrees[0].Path)
	assert.Equal(t, "", detail.Worktrees[0].RemovedAt)
}
