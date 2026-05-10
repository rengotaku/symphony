package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssueResponseClient_PostsBodyToCorrectEndpoint(t *testing.T) {
	var capturedPath, capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		capturedBody = string(buf)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	require.NoError(t, c.Post(context.Background(), thread, "hello"))

	assert.Equal(t, "/repos/owner/repo/issues/42/comments", capturedPath)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(capturedBody), &got))
	assert.Equal(t, "hello", got["body"])
}

func TestIssueResponseClient_FailsWith4xxBodyInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"Validation failed"}`)
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	err := c.Post(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "422")
	assert.Contains(t, err.Error(), "Validation failed")
}

func TestAssertNoLeak_BlocksHostPathsAndSecrets(t *testing.T) {
	cases := []string{
		"/home/takuya/.ssh/id_rsa",
		"check Workspace/symphony for details",
		"export GITHUB_TOKEN=foo",
	}
	for _, c := range cases {
		require.Error(t, AssertNoLeak(c), "must trip on %q", c)
	}
	require.NoError(t, AssertNoLeak("ふつうの返信です"))
}

func TestIssueResponseClient_RefusesToPostLeakyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("server must not be hit when leak guard tripped")
	}))
	defer srv.Close()

	c := NewIssueResponseClient(srv.Client()).withBaseURL(srv.URL)
	err := c.Post(context.Background(), ThreadKey{NameWithOwner: "owner/repo", Number: 1}, "see /home/takuya/secrets")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "leak guard")
}

func TestFormatFallback_NonEmptyAndNoLeak(t *testing.T) {
	body := FormatFallback()
	assert.NotEmpty(t, strings.TrimSpace(body))
	require.NoError(t, AssertNoLeak(body))
}

func TestAssertNoLeak_TokenNameAlone_Passes(t *testing.T) {
	cases := []string{
		"GH_TOKEN",
		"GITHUB_TOKEN の使い方を説明します",
		"set GITHUB_TOKEN in your environment",
		"you need a GITHUB_TOKEN to authenticate",
	}
	for _, c := range cases {
		require.NoError(t, AssertNoLeak(c), "must pass on token name alone: %q", c)
	}
}

func TestAssertNoLeak_TokenWithValue_Blocks(t *testing.T) {
	cases := []string{
		"GH_TOKEN=ghp_xxxxxxxxxxxx",
		`export FOO_SECRET="abc123"`,
		"MY_API_KEY: ghp_abcdefg",
		"export GITHUB_TOKEN=foo",
	}
	for _, c := range cases {
		require.Error(t, AssertNoLeak(c), "must block token with value: %q", c)
	}
}
