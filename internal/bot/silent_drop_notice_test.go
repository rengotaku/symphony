package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSilentDropStore is a minimal in-memory SilentDropNoticeStore for tests.
type fakeSilentDropStore struct {
	last   time.Time
	setErr error
}

func (s *fakeSilentDropStore) GetLastSilentDropNoticeAt(_ context.Context, _ ThreadKey) (time.Time, bool, error) {
	return s.last, !s.last.IsZero(), nil
}

func (s *fakeSilentDropStore) SetLastSilentDropNoticeAt(_ context.Context, _ ThreadKey, at time.Time) error {
	s.last = at
	return s.setErr
}

// fakeSilentDropPoster records every Post call (thread, body) and can
// optionally return an error.
type fakeSilentDropPoster struct {
	posts []struct {
		thread ThreadKey
		body   string
	}
	postErr error
}

func (f *fakeSilentDropPoster) Post(_ context.Context, thread ThreadKey, body string) error {
	f.posts = append(f.posts, struct {
		thread ThreadKey
		body   string
	}{thread, body})
	return f.postErr
}

func TestMaybePostSilentDropNotice_scopeMissingIssue_postsWithReplyTo(t *testing.T) {
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 5}
	replyURL := "https://github.com/owner/repo/issues/5#issuecomment-9999"

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		thread, SilentDropReasonScopeMissingIssue, "alice", time.Now(), replyURL)

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.Equal(t, thread, poster.posts[0].thread)
	assert.True(t, strings.HasPrefix(poster.posts[0].body, "> 返信先:"), "must have reply-to header")
	assert.Contains(t, poster.posts[0].body, "issuecomment-9999")
	assert.Contains(t, poster.posts[0].body, "@alice")
	assert.Contains(t, poster.posts[0].body, "scope")
}

func TestMaybePostSilentDropNotice_scopeMissingPR_PRSpecificBody(t *testing.T) {
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		thread, SilentDropReasonScopeMissingPR, "bob", time.Now(), "")

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0].body, "親 Issue")
	assert.Contains(t, poster.posts[0].body, "@bob")
}

func TestMaybePostSilentDropNotice_externalPR_branchHint(t *testing.T) {
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 99},
		SilentDropReasonExternalPRParentUnknown, "carol", time.Now(), "")

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.Contains(t, poster.posts[0].body, "feat/issue-")
	assert.Contains(t, poster.posts[0].body, "closing keyword")
}

func TestMaybePostSilentDropNotice_throttledWithin24h_doesNotPost(t *testing.T) {
	now := time.Now()
	store := &fakeSilentDropStore{last: now.Add(-1 * time.Hour)}
	poster := &fakeSilentDropPoster{}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		SilentDropReasonScopeMissingIssue, "alice", now, "")

	require.NoError(t, err)
	assert.False(t, posted)
	assert.Empty(t, poster.posts, "throttled notice must not post")
}

func TestMaybePostSilentDropNotice_after24h_postsAgain(t *testing.T) {
	now := time.Now()
	store := &fakeSilentDropStore{last: now.Add(-25 * time.Hour)}
	poster := &fakeSilentDropPoster{}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		SilentDropReasonScopeMissingIssue, "alice", now, "")

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.True(t, store.last.Equal(now), "store must record the new notice time")
}

func TestMaybePostSilentDropNotice_unknownReason_noOps(t *testing.T) {
	store := &fakeSilentDropStore{}
	poster := &fakeSilentDropPoster{}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		SilentDropReason("totally_unknown_reason"), "alice", time.Now(), "")

	require.NoError(t, err)
	assert.False(t, posted)
	assert.Empty(t, poster.posts, "unknown reason must not post")
	assert.True(t, store.last.IsZero(), "store must not be touched")
}

func TestMaybePostSilentDropNotice_postError_returnsErrAndDoesNotRecord(t *testing.T) {
	store := &fakeSilentDropStore{}
	postErr := errors.New("post boom")
	poster := &fakeSilentDropPoster{postErr: postErr}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		SilentDropReasonScopeMissingIssue, "alice", time.Now(), "")

	assert.False(t, posted)
	assert.ErrorIs(t, err, postErr)
	assert.True(t, store.last.IsZero(), "store must not record after a failed post")
}

func TestMaybePostSilentDropNotice_setErrAfterPost_returnsPostedTrue(t *testing.T) {
	// SetLastSilentDropNoticeAt failure after a successful Post is logged
	// non-fatally — the user-visible notice already landed.
	store := &fakeSilentDropStore{setErr: errors.New("db boom")}
	poster := &fakeSilentDropPoster{}

	posted, err := MaybePostSilentDropNotice(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		SilentDropReasonScopeMissingIssue, "alice", time.Now(), "")

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
}
