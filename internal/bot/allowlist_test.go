package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// TestResolveAllowedAuthors_ConfiguredList exercises the happy path: the
// configured list is returned lowercased and "@" prefixes / whitespace are
// trimmed so operators can write `["@Alice", " bob "]` and get the same
// effect as `["alice", "bob"]`.
func TestResolveAllowedAuthors_ConfiguredList(t *testing.T) {
	got := resolveAllowedAuthors([]string{"Alice", " @Bob ", "carol"}, "owner")
	assert.Equal(t, []string{"alice", "bob", "carol"}, got)
}

// TestResolveAllowedAuthors_EmptyDefaultsToOwner is the fail-secure default
// from #75: empty configured list does NOT mean "wide open" — it falls back
// to the repo owner so an operator who forgets to configure anything still
// can mention the bot but no third party can.
func TestResolveAllowedAuthors_EmptyDefaultsToOwner(t *testing.T) {
	got := resolveAllowedAuthors(nil, "Rengotaku")
	assert.Equal(t, []string{"rengotaku"}, got, "empty list must default to repo owner only (fail-secure)")

	got = resolveAllowedAuthors([]string{}, "rengotaku")
	assert.Equal(t, []string{"rengotaku"}, got, "empty slice must behave the same as nil")
}

// TestResolveAllowedAuthors_EmptyAndNoOwnerDropsAll covers the corner
// case where the input repo string is malformed: an empty result makes
// the filter drop every mention on that repo, which is the safer outcome
// than silently allowing everyone. Both nil and a list of whitespace-only
// entries (operator typo) collapse to "no one" — neither falls back to
// "wide open".
func TestResolveAllowedAuthors_EmptyAndNoOwnerDropsAll(t *testing.T) {
	assert.Empty(t, resolveAllowedAuthors(nil, ""))
	assert.Empty(t, resolveAllowedAuthors([]string{"   "}, ""))
}

// TestRepoOwnerOf parses the owner half of a "owner/repo" pair.
func TestRepoOwnerOf(t *testing.T) {
	assert.Equal(t, "owner", repoOwnerOf("owner/repo"))
	assert.Equal(t, "", repoOwnerOf(""))
	assert.Equal(t, "", repoOwnerOf("noslash"))
	assert.Equal(t, "", repoOwnerOf("/repo"))
	assert.Equal(t, "", repoOwnerOf("owner/"))
}

// TestAuthorAllowed_CaseInsensitive: GitHub logins are case-insensitive
// (`Rengotaku` and `rengotaku` are the same person), so the allowlist
// filter must normalise both sides.
func TestAuthorAllowed_CaseInsensitive(t *testing.T) {
	allowed := resolveAllowedAuthors([]string{"rengotaku"}, "")
	assert.True(t, authorAllowed("Rengotaku", allowed))
	assert.True(t, authorAllowed("RENGOTAKU", allowed))
	assert.True(t, authorAllowed("rengotaku", allowed))
	assert.False(t, authorAllowed("notrengotaku", allowed))
}

// TestAuthorAllowed_EmptyLoginRejected: a comment with an unknown author
// (anonymized payload, deleted user) must be dropped even when the
// allowlist itself has matching empty-ish entries.
func TestAuthorAllowed_EmptyLoginRejected(t *testing.T) {
	allowed := []string{""}
	assert.False(t, authorAllowed("", allowed))
}

// TestExtractMentions_AllowlistFilter_AllowsListedDropsOthers is the load-
// bearing #75 behaviour: a configured allowlist lets matched mentions
// through for listed authors and silently drops everyone else (no
// MentionEvent emitted, no comment posted).
func TestExtractMentions_AllowlistFilter_AllowsListedDropsOthers(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 1, Body: "@symphony", User: &CommentUser{Login: "alice"}}, // kept
		{ID: 2, Body: "@symphony", User: &CommentUser{Login: "bob"}},   // dropped: not allowed
	}

	allowed := resolveAllowedAuthors([]string{"alice"}, "owner")
	events := ExtractMentions(thread, comments, 0, aliases, nil, allowed)

	require.Len(t, events, 1)
	assert.Equal(t, int64(1), events[0].CommentID)
	assert.Equal(t, "alice", events[0].AuthorLogin)
}

// TestExtractMentions_AllowlistFilter_EmptyDefaultsToOwner verifies the
// empty-allowlist fallback at the ExtractMentions layer: only the repo
// owner can fire the bot.
func TestExtractMentions_AllowlistFilter_EmptyDefaultsToOwner(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 10, Body: "@symphony", User: &CommentUser{Login: "owner"}},    // kept (repo owner)
		{ID: 11, Body: "@symphony", User: &CommentUser{Login: "stranger"}}, // dropped
	}

	allowed := resolveAllowedAuthors(nil, "owner")
	events := ExtractMentions(thread, comments, 0, aliases, nil, allowed)

	require.Len(t, events, 1)
	assert.Equal(t, "owner", events[0].AuthorLogin)
}

// TestExtractMentions_AllowlistFilter_CaseInsensitive verifies the
// case-insensitive comparison (DoD: "Rengotaku" == "rengotaku") at the
// ExtractMentions layer end-to-end.
func TestExtractMentions_AllowlistFilter_CaseInsensitive(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 20, Body: "@symphony", User: &CommentUser{Login: "Rengotaku"}}, // kept (matches "rengotaku" case-insensitively)
	}

	allowed := resolveAllowedAuthors([]string{"rengotaku"}, "")
	events := ExtractMentions(thread, comments, 0, aliases, nil, allowed)

	require.Len(t, events, 1)
	assert.Equal(t, "Rengotaku", events[0].AuthorLogin, "AuthorLogin must preserve the original casing for downstream display")
}

// TestExtractMentions_AllowlistFilter_BotIsFilteredFirst confirms the
// invariant from "やってはいけないこと #4": a bot login that somehow ends
// up in the allowlist still gets dropped by the IsBot filter that runs
// before the allowlist check.
func TestExtractMentions_AllowlistFilter_BotIsFilteredFirst(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	aliases := []string{"symphony"}
	comments := []Comment{
		{ID: 30, Body: "@symphony", User: &CommentUser{Login: "symphony-bot[bot]", Type: "Bot"}},
	}

	allowed := []string{"symphony-bot[bot]"} // even with the bot itself listed
	events := ExtractMentions(thread, comments, 0, aliases, nil, allowed)

	assert.Empty(t, events, "bot-authored mentions must always be filtered, even if the bot login is in the allowlist")
}

// TestPoller_RepoStream_SilentDropsUnlistedAuthors is the integration-
// shaped test: the poller end-to-end drops a mention from a non-allowed
// user before parent-Issue resolution, and the cursor still advances so
// the comment is not re-evaluated next tick.
func TestPoller_RepoStream_SilentDropsUnlistedAuthors(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		NewETag:    `W/"e1"`,
		Comments: []Comment{
			{ID: 100, Body: "@symphony\nplease", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "alice"}},
			{ID: 101, Body: "@symphony\nattack", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "attacker"}},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()
	cfg.Set("bot.allowed_authors", []string{"alice"}) // attacker is NOT listed

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1, "only the allowlisted author's mention must dispatch")
	assert.Equal(t, int64(100), events[0].CommentID)

	c, _, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	assert.Equal(t, int64(101), c.LastSeenCommentID, "cursor must advance past the dropped comment so it is not re-evaluated next tick")
}

// TestPoller_RepoStream_EmptyAllowlistFallsBackToRepoOwner verifies the
// fail-secure default at the poller layer: with no BotAllowedAuthors
// configured, only the repo owner ("owner" in "owner/repo") gets through.
func TestPoller_RepoStream_EmptyAllowlistFallsBackToRepoOwner(t *testing.T) {
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 9}
	pc := botProjectClient(backlogItem(thread))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{ID: 200, Body: "@symphony\nfrom owner", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "owner"}},
			{ID: 201, Body: "@symphony\nfrom stranger", IssueURL: issueAPIURL(thread), User: &CommentUser{Login: "stranger"}},
		},
	})
	sink := &captureSink{}
	// Override the default test allowlist back to nil so we can exercise
	// the empty-list fail-secure path.
	cfg := func() *config.Config {
		c := &config.Config{}
		c.Set("project_id", "proj-id")
		c.Set("bot.enabled", true)
		c.Set("bot.interval", 100*time.Millisecond)
		c.Set("bot.mention_aliases", []string{"symphony"})
		c.Set("bot.allowed_authors", nil)
		return c
	}()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1, "only the repo owner must dispatch under empty-allowlist fallback")
	assert.Equal(t, "owner", events[0].AuthorLogin)
}
