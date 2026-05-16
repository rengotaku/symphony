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

// TestContainsMention_Positive covers #29's strict rule: the comment's first
// line, trimmed, equals "@" + one of the configured aliases exactly. Aliases
// in config are bare ("symphony", "s") and the matcher prepends "@".
func TestContainsMention_Positive(t *testing.T) {
	aliases := []string{"symphony", "s"}
	cases := []struct {
		name string
		body string
	}{
		{"first line @symphony only", "@symphony"},
		{"first line @symphony with trailing newline", "@symphony\n"},
		{"first line @symphony with leading whitespace", "  @symphony  "},
		{"first line @s short alias", "@s"},
		{"first line @symphony then body lines", "@symphony\nplease look at this"},
		{"first line @s then body lines", "@s\nquick question"},
		{"crlf newline", "@symphony\r\nbody"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.True(t, ContainsMention(tc.body, aliases), "expected mention match in %q", tc.body)
		})
	}
}

// TestContainsMention_LegacyAtPrefix verifies backward-compat: aliases in
// config that already include the "@" prefix still match correctly. The
// matcher strips the leading "@" before re-prepending it, so the result is
// idempotent regardless of whether the operator wrote "symphony" or
// "@symphony".
func TestContainsMention_LegacyAtPrefix(t *testing.T) {
	assert.True(t, ContainsMention("@symphony", []string{"@symphony"}))
	assert.True(t, ContainsMention("@s", []string{"@s"}))
	assert.True(t, ContainsMention("@symphony", []string{"symphony"}))
}

// TestContainsMention_Negative ensures we do not trigger on partial matches,
// alias mixed with text on the first line, alias on subsequent lines, or
// when the comment forgets the "@".
func TestContainsMention_Negative(t *testing.T) {
	aliases := []string{"symphony", "s"}
	cases := []struct {
		name string
		body string
	}{
		{"alias with extra text on first line", "@symphony hello"},
		{"alias mid first line", "hi @symphony please look"},
		{"alias on second line", "first line\n@symphony"},
		{"alias on third line", "first\nsecond\n@symphony"},
		{"old long alias not registered", "@symphony-bot-rengotaku"},
		{"different alias", "@otherbot"},
		{"first line is alias prefix", "@symphonybot"},
		{"missing @ prefix in comment", "symphony"},
		{"empty body", ""},
		{"only newlines", "\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.False(t, ContainsMention(tc.body, aliases), "did not expect mention match in %q", tc.body)
		})
	}
}

// TestContainsMention_AliasReconfig verifies that changing the alias list
// changes which bodies trigger — old aliases stop triggering, new aliases
// start. This exercises the config-driven contract from #29.
func TestContainsMention_AliasReconfig(t *testing.T) {
	old := []string{"symphony"}
	new_ := []string{"bot"}

	body := "@symphony"
	assert.True(t, ContainsMention(body, old))
	assert.False(t, ContainsMention(body, new_), "old alias should no longer trigger after reconfig")

	body2 := "@bot"
	assert.False(t, ContainsMention(body2, old))
	assert.True(t, ContainsMention(body2, new_))
}

// TestContainsMention_EmptyAliasList: with no aliases, nothing triggers.
// `@-only` and bare-`@` entries are also skipped silently.
func TestContainsMention_EmptyAliasList(t *testing.T) {
	assert.False(t, ContainsMention("@symphony", nil))
	assert.False(t, ContainsMention("@symphony", []string{}))
	assert.False(t, ContainsMention("@symphony", []string{""}))
	assert.False(t, ContainsMention("@symphony", []string{"@"}))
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

// TestComment_IssueNumber covers the repo-stream → thread mapping. A repo
// stream comment carries `issue_url` like
// https://api.github.com/repos/owner/repo/issues/123; the bot needs to parse
// the trailing N to map back to a ThreadKey. PR review comments would
// instead carry /pulls/, but the bot doesn't poll that endpoint per #12 scope.
func TestComment_IssueNumber(t *testing.T) {
	cases := []struct {
		name   string
		url    string
		wantN  int
		wantOk bool
	}{
		{"issue url", "https://api.github.com/repos/owner/repo/issues/42", 42, true},
		{"pr-as-issue url", "https://api.github.com/repos/owner/repo/issues/9", 9, true},
		{"large number", "https://api.github.com/repos/owner/repo/issues/100000", 100000, true},
		{"empty url", "", 0, false},
		{"no issues segment", "https://api.github.com/repos/owner/repo/pulls/12", 0, false},
		{"trailing slash", "https://api.github.com/repos/owner/repo/issues/", 0, false},
		{"non-numeric tail", "https://api.github.com/repos/owner/repo/issues/abc", 0, false},
		{"zero number", "https://api.github.com/repos/owner/repo/issues/0", 0, false},
		{"negative number", "https://api.github.com/repos/owner/repo/issues/-5", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Comment{IssueURL: tc.url}
			n, ok := c.IssueNumber()
			assert.Equal(t, tc.wantOk, ok)
			assert.Equal(t, tc.wantN, n)
		})
	}
}

func TestExtractMentions_Filtering(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 1, Body: "@symphony old comment", User: &CommentUser{Login: "alice"}},                        // dropped: ID <= min
		{ID: 2, Body: "no mention here", User: &CommentUser{Login: "bob"}},                                // dropped: no mention
		{ID: 3, Body: "@symphony", User: &CommentUser{Login: "alice"}},                                    // kept
		{ID: 4, Body: "@symphony", User: &CommentUser{Login: "symphony-bot-rengotaku[bot]", Type: "Bot"}}, // dropped: bot
		{ID: 5, Body: "Hi @symphony!", User: &CommentUser{Login: "alice"}},                                // dropped: alias mid-line
		{ID: 6, Body: "@symphony\nquestion", User: &CommentUser{Login: "carol"}},                          // kept
	}

	allowed := []string{"alice", "bob", "carol"}
	events := ExtractMentions(thread, comments, 1, aliases, nil, allowed)

	require.Len(t, events, 2)
	assert.Equal(t, int64(3), events[0].CommentID)
	assert.Equal(t, "alice", events[0].AuthorLogin)
	assert.Equal(t, thread, events[0].Thread)
	assert.Equal(t, int64(6), events[1].CommentID)
	assert.Equal(t, "carol", events[1].AuthorLogin)
}

// TestParseMention_ModelAliasSuffix covers #55's `:<model-alias>` extension.
// The bare `@<alias>` form still matches (no suffix → empty modelAlias). A
// known suffix yields the resolved alias. Unknown / empty / extra-text
// shapes all reject with matched=false so a typo'd suffix surfaces as
// silence rather than billing the wrong model.
func TestParseMention_ModelAliasSuffix(t *testing.T) {
	aliases := []string{"symphony"}
	validModels := []string{"opus", "sonnet"}
	cases := []struct {
		name       string
		body       string
		wantMatch  bool
		wantSuffix string
	}{
		{"bare alias", "@symphony", true, ""},
		{"opus suffix", "@symphony:opus", true, "opus"},
		{"sonnet suffix", "@symphony:sonnet", true, "sonnet"},
		{"opus suffix with body", "@symphony:opus\nplease review", true, "opus"},
		{"unknown suffix rejected", "@symphony:haiku", false, ""},
		{"empty suffix rejected", "@symphony:", false, ""},
		{"trailing text after suffix rejected", "@symphony:opus please", false, ""},
		{"whitespace before colon rejected", "@symphony :opus", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMatch, gotSuffix, gotSlashCmd, gotCmdKind := ParseMention(tc.body, aliases, validModels)
			assert.Equal(t, tc.wantMatch, gotMatch, "matched mismatch for %q", tc.body)
			assert.Equal(t, tc.wantSuffix, gotSuffix, "suffix mismatch for %q", tc.body)
			assert.Equal(t, "", gotSlashCmd, "model-alias suffix form must not populate slashCmd")
			assert.Equal(t, CommandQuery, gotCmdKind, "model-alias suffix form must use CommandQuery")
		})
	}
}

// TestParseMention_NoValidModels confirms backward-compat: when callers
// pass nil for validModelAliases, the bare `@<alias>` form still matches
// but every `:<suffix>` form is rejected. This matches what
// ContainsMention sees today.
func TestParseMention_NoValidModels(t *testing.T) {
	aliases := []string{"symphony"}
	gotMatch, gotSuffix, gotSlashCmd, gotCmdKind := ParseMention("@symphony", aliases, nil)
	assert.True(t, gotMatch)
	assert.Equal(t, "", gotSuffix)
	assert.Equal(t, "", gotSlashCmd)
	assert.Equal(t, CommandQuery, gotCmdKind)

	gotMatch, gotSuffix, gotSlashCmd, gotCmdKind = ParseMention("@symphony:opus", aliases, nil)
	assert.False(t, gotMatch, "no validModels → :<suffix> form rejected")
	assert.Equal(t, "", gotSuffix)
	assert.Equal(t, "", gotSlashCmd)
	assert.Equal(t, CommandQuery, gotCmdKind)
}

// TestParseMention_SlashCommand covers #78's `@<alias> /<command>` form.
// The known `/codereset` command is accepted with a single-space
// separator. Unknown commands, empty `/`, extra trailing text, and
// invalid separators all reject so a typo'd command surfaces as silence
// instead of being misrouted to Q&A.
func TestParseMention_SlashCommand(t *testing.T) {
	aliases := []string{"symphony"}
	cases := []struct {
		name      string
		body      string
		wantMatch bool
		wantCmd   string
	}{
		{"codereset", "@symphony /codereset", true, "codereset"},
		{"codereset with body lines", "@symphony /codereset\nplease reset", true, "codereset"},
		{"codereset crlf", "@symphony /codereset\r\nbody", true, "codereset"},
		{"unknown command rejected", "@symphony /unknown", false, ""},
		{"typo close to codereset rejected", "@symphony /codresete", false, ""},
		{"empty command rejected", "@symphony /", false, ""},
		{"trailing text rejected", "@symphony /codereset please", false, ""},
		{"no space rejected", "@symphony/codereset", false, ""},
		{"tab separator rejected", "@symphony\t/codereset", false, ""},
		{"missing slash rejected", "@symphony codereset", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMatch, gotSuffix, gotSlashCmd, _ := ParseMention(tc.body, aliases, nil)
			assert.Equal(t, tc.wantMatch, gotMatch, "matched mismatch for %q", tc.body)
			assert.Equal(t, "", gotSuffix, "slash-command form must not populate model alias")
			assert.Equal(t, tc.wantCmd, gotSlashCmd, "slash command mismatch for %q", tc.body)
		})
	}
}

// TestExtractMentions_ModelAlias verifies the per-event ModelAlias is
// populated from ParseMention so the dispatcher can route mentions to the
// requested model. Bare `@symphony` keeps ModelAlias empty (= default).
func TestExtractMentions_ModelAlias(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	aliases := []string{"symphony"}
	validModels := []string{"opus", "sonnet"}
	comments := []Comment{
		{ID: 10, Body: "@symphony", User: &CommentUser{Login: "alice"}},
		{ID: 11, Body: "@symphony:opus", User: &CommentUser{Login: "bob"}},
		{ID: 12, Body: "@symphony:sonnet\nplease look", User: &CommentUser{Login: "carol"}},
		{ID: 13, Body: "@symphony:haiku", User: &CommentUser{Login: "dave"}}, // dropped: unknown suffix
	}

	allowed := []string{"alice", "bob", "carol", "dave"}
	events := ExtractMentions(thread, comments, 0, aliases, validModels, allowed)

	require.Len(t, events, 3)
	assert.Equal(t, "", events[0].ModelAlias)
	assert.Equal(t, "opus", events[1].ModelAlias)
	assert.Equal(t, "sonnet", events[2].ModelAlias)
}

// TestExtractMentions_Command verifies #78: the parsed slash command
// is propagated to MentionEvent.Command so the dispatcher can route
// `/codereset` to its dedicated handler. Bare `@symphony` keeps Command
// empty (= Q&A). Unknown commands are silent-dropped by ParseMention
// upstream, so they never reach MentionEvent.
func TestExtractMentions_Command(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 20, Body: "@symphony\nplease check", User: &CommentUser{Login: "alice"}},
		{ID: 21, Body: "@symphony /codereset", User: &CommentUser{Login: "alice"}},
		{ID: 22, Body: "@symphony /unknown", User: &CommentUser{Login: "alice"}}, // dropped
	}

	allowed := []string{"alice"}
	events := ExtractMentions(thread, comments, 0, aliases, nil, allowed)

	require.Len(t, events, 2)
	assert.Equal(t, int64(20), events[0].CommentID)
	assert.Equal(t, "", events[0].SlashCmd, "bare mention is Q&A (empty slash command)")
	assert.Equal(t, int64(21), events[1].CommentID)
	assert.Equal(t, "codereset", events[1].SlashCmd)
}

// TestExtractMentions_CommandAllowlistDropped verifies that the
// author allowlist runs even for slash commands — an off-list user
// cannot trigger `/codereset` (#78 やってはいけないこと #3).
func TestExtractMentions_CommandAllowlistDropped(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 7}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 30, Body: "@symphony /codereset", User: &CommentUser{Login: "mallory"}},
	}

	events := ExtractMentions(thread, comments, 0, aliases, nil, []string{"alice"})

	assert.Empty(t, events, "off-allowlist /codereset must be silent-dropped")
}

// TestCommentClient_FetchRepoStream_200Decodes verifies a happy-path repo-
// stream response decodes into Comment slice and captures both the new ETag
// and X-Poll-Interval. It also asserts the URL targets
// /repos/{repo}/issues/comments and carries since/per_page/sort=updated.
//
// Sort=updated direction=asc is mandatory because the poller uses
// updated_at-driven `since` advancement; a desc sort would silently break
// cursor monotonicity (#31 Decision Log point).
func TestCommentClient_FetchRepoStream_200Decodes(t *testing.T) {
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
            {"id": 100, "body": "@symphony hi", "html_url": "https://github.com/o/r/issues/1#issuecomment-100", "issue_url": "https://api.github.com/repos/owner/repo/issues/1", "created_at": "2026-05-09T10:01:00Z", "user": {"login": "alice", "type": "User"}},
            {"id": 101, "body": "not relevant", "html_url": "https://github.com/o/r/issues/2#issuecomment-101", "issue_url": "https://api.github.com/repos/owner/repo/issues/2", "created_at": "2026-05-09T10:02:00Z", "user": {"login": "bob", "type": "User"}}
        ]`))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	res, err := c.FetchRepoStream(context.Background(), "owner/repo", since, "old-etag")

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.False(t, res.NotModified)
	assert.Equal(t, `W/"new-etag"`, res.NewETag)
	assert.Equal(t, 60*time.Second, res.PollInterval)
	require.Len(t, res.Comments, 2)
	assert.Equal(t, int64(100), res.Comments[0].ID)
	assert.Equal(t, "https://api.github.com/repos/owner/repo/issues/1", res.Comments[0].IssueURL)
	n, ok := res.Comments[0].IssueNumber()
	assert.True(t, ok)
	assert.Equal(t, 1, n)
	assert.Contains(t, gotURL, "/repos/owner/repo/issues/comments")
	assert.Contains(t, gotURL, "since=2026-05-09T10%3A00%3A00Z")
	assert.Contains(t, gotURL, "per_page=100")
	assert.Contains(t, gotURL, "sort=updated")
	assert.Contains(t, gotURL, "direction=asc")
	assert.Equal(t, "old-etag", gotIfNoneMatch)
}

// TestCommentClient_FetchRepoStream_304SkipsBody verifies that a 304 response
// short-circuits decoding entirely. The handler intentionally writes a
// non-JSON body that would fail json.Unmarshal if the client tried to read
// it.
func TestCommentClient_FetchRepoStream_304SkipsBody(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Poll-Interval", "120")
		w.WriteHeader(http.StatusNotModified)
		_, _ = w.Write([]byte("this is not json and would break Unmarshal"))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	res, err := c.FetchRepoStream(context.Background(), "owner/repo", time.Time{}, `W/"prev"`)

	require.NoError(t, err)
	assert.True(t, res.NotModified)
	assert.Empty(t, res.Comments, "304 must not parse the response body")
	assert.Equal(t, `W/"prev"`, res.NewETag, "304 should preserve caller's ETag when server omits it")
	assert.Equal(t, 120*time.Second, res.PollInterval)
	assert.Equal(t, int32(1), hits.Load())
}

// TestCommentClient_FetchRepoStream_OmitsSinceWhenZero is a regression guard
// for first-poll seeding: when caller passes time.Time{} we must NOT include
// `since=0001-01-01...` in the URL, because GitHub returns "validation
// failed" on out-of-range timestamps.
func TestCommentClient_FetchRepoStream_OmitsSinceWhenZero(t *testing.T) {
	var gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	c := NewCommentClient(srv.Client()).withBaseURL(srv.URL)
	_, err := c.FetchRepoStream(context.Background(), "owner/repo", time.Time{}, "")
	require.NoError(t, err)

	assert.NotContains(t, gotURL, "since=")
}
