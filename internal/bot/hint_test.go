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

// fakeHintStore is a minimal in-memory HintStore for hint tests.
type fakeHintStore struct {
	last   time.Time
	setErr error
}

func (s *fakeHintStore) GetLastHintAt(_ context.Context, _ ThreadKey) (time.Time, bool, error) {
	return s.last, !s.last.IsZero(), nil
}

func (s *fakeHintStore) SetLastHintAt(_ context.Context, _ ThreadKey, at time.Time) error {
	s.last = at
	return s.setErr
}

// fakeHintPoster records Post calls and optionally returns an error.
type fakeHintPoster struct {
	posts   []string
	postErr error
}

func (f *fakeHintPoster) Post(_ context.Context, _ ThreadKey, body string) error {
	f.posts = append(f.posts, body)
	return f.postErr
}

func TestMaybePostHint_withReplyToURL_prependsHeader(t *testing.T) {
	store := &fakeHintStore{}
	poster := &fakeHintPoster{}
	replyURL := "https://github.com/owner/repo/issues/5#issuecomment-9999"

	posted, err := MaybePostHint(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		"alice", time.Now(), replyURL)

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.True(t, strings.HasPrefix(poster.posts[0], "> 返信先:"), "hint must have reply-to header")
	assert.Contains(t, poster.posts[0], "issuecomment-9999")
}

func TestMaybePostHint_withoutReplyToURL_noHeader(t *testing.T) {
	store := &fakeHintStore{}
	poster := &fakeHintPoster{}

	posted, err := MaybePostHint(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		"alice", time.Now(), "")

	require.NoError(t, err)
	assert.True(t, posted)
	require.Len(t, poster.posts, 1)
	assert.False(t, strings.HasPrefix(poster.posts[0], "> 返信先:"), "hint without URL must not have reply-to header")
}

func TestMaybePostHint_throttled_doesNotPost(t *testing.T) {
	store := &fakeHintStore{last: time.Now().Add(-1 * time.Hour)}
	poster := &fakeHintPoster{}

	posted, err := MaybePostHint(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		"alice", time.Now(), "https://example.com")

	require.NoError(t, err)
	assert.False(t, posted)
	assert.Empty(t, poster.posts, "throttled hint must not post")
}

func TestMaybePostHint_postError_returnsFalseAndError(t *testing.T) {
	store := &fakeHintStore{}
	postErr := errors.New("post boom")
	poster := &fakeHintPoster{postErr: postErr}

	posted, err := MaybePostHint(context.Background(), store, poster,
		ThreadKey{NameWithOwner: "owner/repo", Number: 5},
		"alice", time.Now(), "")

	assert.False(t, posted)
	assert.ErrorIs(t, err, postErr)
}
