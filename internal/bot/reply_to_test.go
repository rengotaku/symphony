package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTasksPosterForReplyTo is a minimal TasksCommentPoster implementation for
// testing the replyToPoster wrapper without depending on the tasks_test.go type.
type fakeTasksPosterForReplyTo struct {
	posts    []string
	getIDs   []string
	postErr  error
	getIDErr error
}

func (f *fakeTasksPosterForReplyTo) Post(_ context.Context, _ ThreadKey, body string) error {
	f.posts = append(f.posts, body)
	return f.postErr
}

func (f *fakeTasksPosterForReplyTo) PostGetID(_ context.Context, _ ThreadKey, body string) (int64, error) {
	f.getIDs = append(f.getIDs, body)
	return 42, f.getIDErr
}

func TestWithReplyTo_emptyURL_returnsInnerUnchanged(t *testing.T) {
	inner := &fakeTasksPosterForReplyTo{}
	result := withReplyTo(inner, "")
	assert.Same(t, inner, result, "withReplyTo with empty URL must return inner unchanged")
}

func TestWithReplyTo_nonEmptyURL_returnsWrappedPoster(t *testing.T) {
	inner := &fakeTasksPosterForReplyTo{}
	result := withReplyTo(inner, "https://example.com/issues/1#issuecomment-42")
	assert.NotSame(t, inner, result, "withReplyTo with non-empty URL must return a new wrapper")
}

func TestReplyToPoster_Post_prependsHeader(t *testing.T) {
	inner := &fakeTasksPosterForReplyTo{}
	poster := withReplyTo(inner, "https://github.com/owner/repo/issues/1#issuecomment-100")

	err := poster.Post(context.Background(), ThreadKey{}, "original body")
	require.NoError(t, err)

	require.Len(t, inner.posts, 1)
	assert.True(t, strings.HasPrefix(inner.posts[0], "> 返信先:"), "Post must prepend reply-to blockquote")
	assert.Contains(t, inner.posts[0], "issuecomment-100", "Post must include the reply-to URL")
	assert.Contains(t, inner.posts[0], "original body", "Post must include the original body")
}

func TestReplyToPoster_PostGetID_prependsHeader(t *testing.T) {
	inner := &fakeTasksPosterForReplyTo{}
	poster := withReplyTo(inner, "https://github.com/owner/repo/issues/1#issuecomment-200")

	id, err := poster.PostGetID(context.Background(), ThreadKey{}, "breakdown result")
	require.NoError(t, err)
	assert.Equal(t, int64(42), id)

	require.Len(t, inner.getIDs, 1)
	assert.True(t, strings.HasPrefix(inner.getIDs[0], "> 返信先:"), "PostGetID must prepend reply-to blockquote")
	assert.Contains(t, inner.getIDs[0], "issuecomment-200")
	assert.Contains(t, inner.getIDs[0], "breakdown result")
}

func TestReplyToPoster_Post_blankLineBetweenHeaderAndBody(t *testing.T) {
	inner := &fakeTasksPosterForReplyTo{}
	poster := withReplyTo(inner, "https://github.com/owner/repo/issues/5#issuecomment-999")

	require.NoError(t, poster.Post(context.Background(), ThreadKey{}, "body text"))

	require.Len(t, inner.posts, 1)
	// The header line ends with the URL, then there's a blank line, then the body.
	assert.Contains(t, inner.posts[0], "\n\nbody text", "blank line required between header and body")
}

func TestReplyToPoster_Post_propagatesError(t *testing.T) {
	postErr := errors.New("post failed")
	inner := &fakeTasksPosterForReplyTo{postErr: postErr}
	poster := withReplyTo(inner, "https://github.com/owner/repo/issues/1#issuecomment-1")

	err := poster.Post(context.Background(), ThreadKey{}, "body")
	assert.ErrorIs(t, err, postErr)
}
