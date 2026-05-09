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

// TestContainsMention_Positive covers the boundary cases the issue's DoD
// calls out: end of body, end of line, after whitespace, after punctuation.
func TestContainsMention_Positive(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"plain", "hi @symphony-bot-rengotaku please look"},
		{"trailing space", "@symphony-bot-rengotaku "},
		{"start of body", "@symphony-bot-rengotaku at the very start"},
		{"end of body", "look at this @symphony-bot-rengotaku"},
		{"newline boundary", "first line\n@symphony-bot-rengotaku\nbye"},
		{"trailing punct comma", "thanks @symphony-bot-rengotaku, please review"},
		{"trailing punct period", "ping @symphony-bot-rengotaku."},
		{"trailing punct exclaim", "yo @symphony-bot-rengotaku!"},
		{"trailing punct colon", "@symphony-bot-rengotaku: any thoughts?"},
		{"japanese trailing", "@symphony-bot-rengotakuさん"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.True(t, ContainsMention(tc.body), "expected mention match in %q", tc.body)
		})
	}
}

// TestContainsMention_Negative covers the explicit "must not match" cases:
// hyphenated bot username extensions, alphanumeric extensions, and mid-word
// `@` (which GitHub itself does not treat as a mention).
func TestContainsMention_Negative(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"hyphen extension", "ping @symphony-bot-rengotaku-foo"},
		{"alphanumeric extension", "ping @symphony-bot-rengotakuextra"},
		{"midword at", "lookatthis foo@symphony-bot-rengotaku"},
		{"different bot", "@symphony-bot-someoneelse"},
		{"mention without at", "symphony-bot-rengotaku is the bot"},
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.False(t, ContainsMention(tc.body), "did not expect mention match in %q", tc.body)
		})
	}
}

// TestComment_IsBot covers Decision Log #13: detect by author.type or `[bot]`
// suffix rather than a hardcoded login.
func TestComment_IsBot(t *testing.T) {
	cases := []struct {
		name string
		c    Comment
		want bool
	}{
		{"type Bot", Comment{User: &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "Bot"}}, true},
		{"login suffix only", Comment{User: &CommentUser{Login: "dependabot[bot]", Type: "User"}}, true},
		{"plain user", Comment{User: &CommentUser{Login: "alice", Type: "User"}}, false},
		{"nil user", Comment{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.c.IsBot())
		})
	}
}

func TestExtractMentions_Filtering(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	comments := []Comment{
		{ID: 1, Body: "@symphony-bot-rengotaku old comment", User: &CommentUser{Login: "alice"}},
		{ID: 2, Body: "no mention here", User: &CommentUser{Login: "bob"}},
		{ID: 3, Body: "@symphony-bot-rengotaku echo", User: &CommentUser{Login: "alice"}},
		{ID: 4, Body: "@symphony-bot-rengotaku from a bot", User: &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "Bot"}},
		{ID: 5, Body: "@symphony-bot-rengotaku-foo not a real mention", User: &CommentUser{Login: "alice"}},
		{ID: 6, Body: "Hi @symphony-bot-rengotaku!", User: &CommentUser{Login: "carol"}},
	}

	events := ExtractMentions(thread, comments, 1)

	require.Len(t, events, 2)
	assert.Equal(t, int64(3), events[0].CommentID)
	assert.Equal(t, "alice", events[0].AuthorLogin)
	assert.Equal(t, thread, events[0].Thread)
	assert.Equal(t, int64(6), events[1].CommentID)
	assert.Equal(t, "carol", events[1].AuthorLogin)
}

// TestCommentClient_FetchSince_200Decodes verifies a happy-path response
// produces the expected Comment slice and captures both the new ETag and
// X-Poll-Interval. It also asserts the request URL carries the `since` and
// per_page query params, since misformatted queries silently return all
// comments and would defeat diff polling.
func TestCommentClient_FetchSince_200Decodes(t *testing.T) {
	since := time.Date(2026, 5, 9, 10, 0, 0, 0, time.UTC)
	var gotURL, gotIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		w.Header().Set("ETag", `W/"new-etag"`)
		w.Header().Set("X-Poll-Interval", "60")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[
            {"id": 100, "body": "@symphony-bot-rengotaku hi", "html_url": "https://github.com/o/r/issues/1#issuecomment-100", "created_at": "2026-05-09T10:01:00Z", "user": {"login": "alice", "type": "User"}},
            {"id": 101, "body": "not relevant", "html_url": "https://github.com/o/r/issues/1#issuecomment-101", "created_at": "2026-05-09T10:02:00Z", "user": {"login": "bob", "type": "User"}}
        ]`))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	res, err := c.FetchSince(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, since, "old-etag")

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.False(t, res.NotModified)
	assert.Equal(t, `W/"new-etag"`, res.NewETag)
	assert.Equal(t, 60*time.Second, res.PollInterval)
	require.Len(t, res.Comments, 2)
	assert.Equal(t, int64(100), res.Comments[0].ID)
	assert.Contains(t, gotURL, "/repos/owner/repo/issues/1/comments")
	assert.Contains(t, gotURL, "since=2026-05-09T10%3A00%3A00Z")
	assert.Contains(t, gotURL, "per_page=100")
	assert.Equal(t, "old-etag", gotIfNoneMatch)
}

// TestCommentClient_FetchSince_304SkipsBody verifies that a 304 response
// short-circuits decoding entirely. The handler intentionally writes a
// non-JSON body that would fail json.Unmarshal if the client tried to read
// it, which would make this test fail loudly on regression.
func TestCommentClient_FetchSince_304SkipsBody(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Poll-Interval", "120")
		w.WriteHeader(http.StatusNotModified)
		_, _ = w.Write([]byte("this is not json and would break Unmarshal"))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	res, err := c.FetchSince(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, time.Time{}, `W/"prev"`)

	require.NoError(t, err)
	assert.True(t, res.NotModified)
	assert.Empty(t, res.Comments, "304 must not parse the response body")
	assert.Equal(t, `W/"prev"`, res.NewETag, "304 should preserve caller's ETag when server omits it")
	assert.Equal(t, 120*time.Second, res.PollInterval)
	assert.Equal(t, int32(1), hits.Load())
}

// TestCommentClient_FetchSince_OmitsSinceWhenZero is a regression guard for
// first-poll seeding: when caller passes time.Time{} we must NOT include
// `since=0001-01-01...` in the URL, because GitHub returns "validation
// failed" on out-of-range timestamps.
func TestCommentClient_FetchSince_OmitsSinceWhenZero(t *testing.T) {
	var gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	_, err := c.FetchSince(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, time.Time{}, "")
	require.NoError(t, err)

	assert.NotContains(t, gotURL, "since=")
}
