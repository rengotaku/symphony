package bot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPoller_SilentDropNotice_ScopeMissingIssue verifies #481 path 1:
// an allow-listed author's @-mention on an Issue whose project item is
// out of scope produces a 24h-throttled UX notice on the Issue itself.
func TestPoller_SilentDropNotice_ScopeMissingIssue(t *testing.T) {
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	pc := botProjectClient(backlogItem(inScope))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:       300,
				Body:     "@symphony\nlost mention",
				IssueURL: issueAPIURL(outOfScope),
				HTMLURL:  "https://github.com/owner/repo/issues/99#issuecomment-300",
				User:     &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithSilentDropNotice(store, poster)
	require.NoError(t, p.tick(context.Background()))

	require.Empty(t, sink.snapshot(), "scope-missing mention must not dispatch")
	require.Len(t, poster.posts, 1, "scope-missing Issue mention must trigger one silent-drop notice")
	assert.Equal(t, outOfScope, poster.posts[0].thread, "notice must target the Issue the mention lived on")
	assert.Contains(t, poster.posts[0].body, "@alice")
	assert.Contains(t, poster.posts[0].body, "issuecomment-300", "notice must include reply-to URL")
}

// TestPoller_SilentDropNotice_ScopeMissingPR verifies #481 path 2:
// a PR-conversation mention whose parent Issue is out of scope (#481 root
// case — Issue just CLOSED) produces a notice on the PR thread.
func TestPoller_SilentDropNotice_ScopeMissingPR(t *testing.T) {
	// Parent Issue #5 is in scope. The PR #200 is linked to Issue #99
	// which is NOT in scope. resolveTopic returns "scope_missing_pr".
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 5}
	prThread := ThreadKey{NameWithOwner: "owner/repo", Number: 200}
	pc := botProjectClient(backlogItem(inScope))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:       400,
				Body:     "@symphony\nコンフリクト対応",
				IssueURL: prIssueAPIURL("owner/repo", prThread.Number),
				HTMLURL:  prHTMLURL("owner/repo", prThread.Number, 400),
				User:     &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	resolver.set(prThread.Number, 99) // parent is out of scope
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil).
		WithSilentDropNotice(store, poster)
	require.NoError(t, p.tick(context.Background()))

	require.Empty(t, sink.snapshot(), "PR mention with out-of-scope parent must not dispatch")
	require.Len(t, poster.posts, 1, "scope-missing PR mention must trigger one notice")
	assert.Equal(t, prThread, poster.posts[0].thread, "notice must target the PR, not the parent Issue")
	assert.Contains(t, poster.posts[0].body, "親 Issue", "PR-side body must mention the parent Issue")
	assert.Contains(t, poster.posts[0].body, "@alice")
}

// TestPoller_SilentDropNotice_ExternalPR verifies #481 path 3:
// a PR mention whose parent Issue cannot be resolved (external PR / no
// linking) produces a notice on the PR thread with a recovery hint.
func TestPoller_SilentDropNotice_ExternalPR(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	prThread := ThreadKey{NameWithOwner: "owner/repo", Number: 777}
	pc := botProjectClient(backlogItem(parent))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:       500,
				Body:     "@symphony\nhelp?",
				IssueURL: prIssueAPIURL("owner/repo", prThread.Number),
				HTMLURL:  prHTMLURL("owner/repo", prThread.Number, 500),
				User:     &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver() // unresolved → external_pr_parent_unknown
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil).
		WithSilentDropNotice(store, poster)
	require.NoError(t, p.tick(context.Background()))

	require.Empty(t, sink.snapshot(), "external PR mention must not dispatch")
	require.Len(t, poster.posts, 1, "external-PR mention must trigger one notice")
	assert.Equal(t, prThread, poster.posts[0].thread)
	assert.Contains(t, poster.posts[0].body, "feat/issue-", "external-PR body must include the branch-naming recovery hint")
}

// TestPoller_SilentDropNotice_DisallowedAuthor_NeverPosts is the
// security-critical assertion: an author NOT in BotAllowedAuthors must
// never trigger a notice, regardless of the resolveTopic outcome. This
// matches PR #75's rationale (no side-channel signal to attacker-driven
// traffic) and is explicitly carved out in #481's user decision.
func TestPoller_SilentDropNotice_DisallowedAuthor_NeverPosts(t *testing.T) {
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	pc := botProjectClient(backlogItem(inScope))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:       301,
				Body:     "@symphony\nscope miss but attacker",
				IssueURL: issueAPIURL(outOfScope),
				HTMLURL:  "https://github.com/owner/repo/issues/99#issuecomment-301",
				User:     &CommentUser{Login: "attacker-not-on-allowlist"},
			},
		},
	})
	sink := &captureSink{}
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithSilentDropNotice(store, poster)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot())
	assert.Empty(t, poster.posts, "disallowed-author mention must NEVER trigger a silent-drop notice (#75 / #481 carve-out)")
}

// TestPoller_SilentDropNotice_Unwired_NoCrash guarantees the legacy nil
// path keeps working: NewPoller without WithSilentDropNotice must not
// panic on the scope-missing branch and must not contact any poster.
func TestPoller_SilentDropNotice_Unwired_NoCrash(t *testing.T) {
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	outOfScope := ThreadKey{NameWithOwner: "owner/repo", Number: 99}
	pc := botProjectClient(backlogItem(inScope))
	repos := newMemRepoStore()
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo:         "owner/repo",
		LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{
		StatusCode: 200,
		Comments: []Comment{
			{
				ID:       302,
				Body:     "@symphony\nfoo",
				IssueURL: issueAPIURL(outOfScope),
				HTMLURL:  "https://github.com/owner/repo/issues/99#issuecomment-302",
				User:     &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).WithCommentPolling(repos, commenter, sink) // no WithSilentDropNotice
	require.NoError(t, p.tick(context.Background()))
	assert.Empty(t, sink.snapshot())
}
