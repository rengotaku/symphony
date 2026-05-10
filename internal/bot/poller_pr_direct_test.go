package bot

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePRResolver records ResolveParentIssue calls and returns canned
// parent-issue numbers keyed by PR number. Tests can also queue an error
// to drive the negative-cache path.
type fakePRResolver struct {
	mu      sync.Mutex
	parents map[int]int // PR number → parent Issue number (0 = unresolved)
	err     error
	calls   []fakePRResolveCall
}

type fakePRResolveCall struct {
	Owner string
	Name  string
	PR    int
}

func newFakePRResolver() *fakePRResolver {
	return &fakePRResolver{parents: map[int]int{}}
}

func (f *fakePRResolver) set(pr, parent int) { f.parents[pr] = parent }
func (f *fakePRResolver) setError(err error) { f.err = err }
func (f *fakePRResolver) ResolveParentIssue(_ context.Context, owner, name string, pr int) (issueNumber int, method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakePRResolveCall{Owner: owner, Name: name, PR: pr})
	if f.err != nil {
		return 0, "", f.err
	}
	if p, ok := f.parents[pr]; ok {
		return p, "branch_name", nil
	}
	return 0, "", nil
}

func (f *fakePRResolver) callsSnapshot() []fakePRResolveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakePRResolveCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// fakeReviewCommenter mirrors fakeRepoCommenter for /pulls/comments.
type fakeReviewCommenter struct {
	mu      sync.Mutex
	results map[string][]ReviewFetchResult
	calls   []fakeRepoFetchCall
}

func newFakeReviewCommenter() *fakeReviewCommenter {
	return &fakeReviewCommenter{results: map[string][]ReviewFetchResult{}}
}

func (f *fakeReviewCommenter) queue(repo string, r ReviewFetchResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[repo] = append(f.results[repo], r)
}

func (f *fakeReviewCommenter) FetchPRReviewStream(_ context.Context, repo string, since time.Time, etag string) (*ReviewFetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeRepoFetchCall{Repo: repo, Since: since, ETag: etag})
	rs := f.results[repo]
	if len(rs) == 0 {
		return &ReviewFetchResult{NotModified: true}, nil
	}
	r := rs[0]
	f.results[repo] = rs[1:]
	return &r, nil
}

func prHTMLURL(repo string, prNumber int, id int64) string {
	return "https://github.com/" + repo + "/pull/" + strconv.Itoa(prNumber) + "#issuecomment-" + strconv.FormatInt(id, 10)
}

// prIssueAPIURL is the /issues/{N} api URL GitHub uses for PR-conversation
// comments (the /issues/comments endpoint returns both Issue and PR
// conversation rows with this shape; PR-ness is inferred from the html_url).
func prIssueAPIURL(repo string, prNumber int) string {
	return "https://api.github.com/repos/" + repo + "/issues/" + strconv.Itoa(prNumber)
}

func pullsAPIURL(repo string, prNumber int) string {
	return "https://api.github.com/repos/" + repo + "/pulls/" + strconv.Itoa(prNumber)
}

// TestPoller_PRConversation_RoutesToParentIssueThread verifies that a
// `@symphony` mention on a PR's conversation tab fires a MentionEvent
// whose Thread is the parent Issue (so the dispatcher's state stays
// keyed on the work item) while Source points at the PR.
func TestPoller_PRConversation_RoutesToParentIssueThread(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	pc := botProjectClient(backlogItem(parent))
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
			{
				ID:        500,
				Body:      "@symphony\ncan you rebase?",
				IssueURL:  prIssueAPIURL("owner/repo", pr.Number),
				HTMLURL:   prHTMLURL("owner/repo", pr.Number, 500),
				CreatedAt: time.Now(),
				User:      &CommentUser{Login: "alice"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, parent, events[0].Thread, "state key must be the parent Issue's thread")
	assert.Equal(t, pr, events[0].Source, "source must be the PR thread the comment lives on")
	assert.Equal(t, SourceKindPRConversation, events[0].SourceKind)
	assert.Equal(t, "issue 42", events[0].IssueTitle, "metadata must come from the parent Issue's Project item")
}

// TestPoller_PRConversation_SilentSkipsExternalPR covers parent #37 ① 外部 PR:
// a PR whose branch does not encode an Issue and whose
// closingIssuesReferences is empty must be dropped without producing a
// MentionEvent, but the cursor still advances so the comment is not
// re-evaluated.
func TestPoller_PRConversation_SilentSkipsExternalPR(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(parent))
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
			{
				ID:       600,
				Body:     "@symphony\nhelp?",
				IssueURL: prIssueAPIURL("owner/repo", 777),
				HTMLURL:  prHTMLURL("owner/repo", 777, 600),
				User:     &CommentUser{Login: "external-dev"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "external PR mention must be silently skipped")
	c, _, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	assert.Equal(t, int64(600), c.LastSeenCommentID, "cursor must still advance past the skipped comment")
}

// TestPoller_PRConversation_SkipsWhenParentIssueOutOfScope verifies that
// when the resolver maps a PR to a parent Issue that is NOT currently in
// Backlog/In Review, the mention is dropped (per #37 論点 14): the bot
// only acts when the parent Issue is actively being worked.
func TestPoller_PRConversation_SkipsWhenParentIssueOutOfScope(t *testing.T) {
	// Project has Issue #5 in Backlog, but the PR (#200) is linked to
	// Issue #99 which is NOT in the project.
	inScope := ThreadKey{NameWithOwner: "owner/repo", Number: 5}
	pc := botProjectClient(backlogItem(inScope))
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
			{
				ID:       700,
				Body:     "@symphony\nlook",
				IssueURL: prIssueAPIURL("owner/repo", 200),
				HTMLURL:  prHTMLURL("owner/repo", 200, 700),
				User:     &CommentUser{Login: "dev"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	resolver.set(200, 99) // parent Issue #99 NOT in scope
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot(), "out-of-scope parent must silently skip")
}

// TestPoller_PRConversation_ResolverErrorIsNegativeCached verifies that
// when ResolveParentIssue returns an error, the same PR is not retried
// inside the same tick — the per-tick prParentCache stores a 0 entry to
// short-circuit duplicate lookups across the conversation + review-line
// streams.
func TestPoller_PRConversation_ResolverErrorIsNegativeCached(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(parent))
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
			{ID: 800, Body: "@symphony\na", IssueURL: prIssueAPIURL("owner/repo", 50), HTMLURL: prHTMLURL("owner/repo", 50, 800), User: &CommentUser{Login: "dev"}},
			{ID: 801, Body: "@symphony\nb", IssueURL: prIssueAPIURL("owner/repo", 50), HTMLURL: prHTMLURL("owner/repo", 50, 801), User: &CommentUser{Login: "dev"}},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	resolver.setError(errors.New("graphql 500"))
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, nil)
	require.NoError(t, p.tick(context.Background()))

	assert.Empty(t, sink.snapshot())
	calls := resolver.callsSnapshot()
	assert.Len(t, calls, 1, "second comment on same PR must hit the per-tick negative cache, not re-query GraphQL")
}

// TestPoller_PRReviewLine_RoutesAndCarriesDiffContext verifies the
// /pulls/comments stream emits a MentionEvent with SourceKindPRReviewLine
// and a populated ReviewLineContext.
func TestPoller_PRReviewLine_RoutesAndCarriesDiffContext(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	pr := ThreadKey{NameWithOwner: "owner/repo", Number: 101}
	pc := botProjectClient(backlogItem(parent))
	repos := newMemRepoStore()
	// Pre-seed both cursors so we don't gate on first-poll seeding.
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	require.NoError(t, repos.Upsert(context.Background(), RepoCursor{
		Repo: "owner/repo#pulls", LastPolledAt: time.Now().Add(-1 * time.Hour),
	}))
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{StatusCode: 304, NotModified: true})
	reviewer := newFakeReviewCommenter()
	reviewer.queue("owner/repo", ReviewFetchResult{
		StatusCode: 200,
		NewETag:    `W/"pr1"`,
		Comments: []ReviewComment{
			{
				ID:             900,
				Body:           "@symphony\nwhy is this nil-checked twice?",
				PullRequestURL: pullsAPIURL("owner/repo", pr.Number),
				HTMLURL:        "https://github.com/owner/repo/pull/101#discussion_r900",
				Path:           "internal/x/y.go",
				Line:           42,
				DiffHunk:       "@@ -40,3 +40,5 @@\n+ if x != nil {",
				InReplyToID:    881,
				CreatedAt:      time.Now(),
				User:           &CommentUser{Login: "reviewer"},
			},
		},
	})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	resolver.set(pr.Number, parent.Number)
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer)
	require.NoError(t, p.tick(context.Background()))

	events := sink.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, parent, events[0].Thread, "state key must be parent Issue")
	assert.Equal(t, pr, events[0].Source, "source must be the PR")
	assert.Equal(t, SourceKindPRReviewLine, events[0].SourceKind)
	assert.Equal(t, "internal/x/y.go", events[0].ReviewContext.Path)
	assert.Equal(t, 42, events[0].ReviewContext.Line)
	assert.Equal(t, int64(881), events[0].ReviewContext.InReplyToID)
	assert.Contains(t, events[0].ReviewContext.DiffHunk, "+ if x != nil")
}

// TestPoller_PRReviewLine_CursorIsolatedFromConversation verifies the
// /pulls/comments cursor is stored under a namespaced key so a 304 on
// /issues/comments does not stomp the review-line ETag.
func TestPoller_PRReviewLine_CursorIsolatedFromConversation(t *testing.T) {
	parent := ThreadKey{NameWithOwner: "owner/repo", Number: 1}
	pc := botProjectClient(backlogItem(parent))
	repos := newMemRepoStore()
	commenter := newFakeRepoCommenter()
	commenter.queue("owner/repo", FetchResult{StatusCode: 200, NewETag: `W/"conv"`})
	reviewer := newFakeReviewCommenter()
	reviewer.queue("owner/repo", ReviewFetchResult{StatusCode: 200, NewETag: `W/"pulls"`})
	sink := &captureSink{}
	resolver := newFakePRResolver()
	cfg := botTestConfig()

	p := NewPoller(pc, cfg).
		WithCommentPolling(repos, commenter, sink).
		WithPRDirectMentions(resolver, reviewer)
	require.NoError(t, p.tick(context.Background()))

	conv, ok, err := repos.Get(context.Background(), "owner/repo")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `W/"conv"`, conv.LastETag)

	pulls, ok, err := repos.Get(context.Background(), "owner/repo#pulls")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, `W/"pulls"`, pulls.LastETag, "review-line cursor must live under a namespaced key")
}
