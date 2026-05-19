package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner"
)

// fakeSyncStore implements SyncStore for tests.
type fakeSyncStore struct {
	proposalID  string
	commentID   int64
	points      []SyncPoint
	setErr      error
	clearCalled bool
}

func (f *fakeSyncStore) GetSyncProposal(_ context.Context, _ ThreadKey) (proposalID string, commentID int64, points []SyncPoint, err error) {
	return f.proposalID, f.commentID, f.points, nil
}

func (f *fakeSyncStore) SetSyncProposal(_ context.Context, _ ThreadKey, proposalID string, commentID int64, points []SyncPoint) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.proposalID = proposalID
	f.commentID = commentID
	f.points = points
	return nil
}

func (f *fakeSyncStore) ClearSyncProposal(_ context.Context, _ ThreadKey) error {
	f.clearCalled = true
	return nil
}

func syncTestConfig() *config.Config {
	return &config.Config{
		GHClassicToken:    "classic-token",
		BotModels:         map[string]string{"opus": "claude-opus-4-7"},
		BotMentionAliases: []string{"symphony"},
	}
}

func syncTestThread() ThreadKey {
	return ThreadKey{NameWithOwner: "owner/repo", Number: 42}
}

// TestExactApprovalTemplate verifies that valid approval templates are parsed correctly.
func TestExactApprovalTemplate(t *testing.T) {
	aliases := []string{"symphony"}
	models := []string{"opus"}

	t.Run("approve all", func(t *testing.T) {
		nums, isReject, ok := ParseApprovalCommand("@symphony:opus sync approve all", aliases, models)
		require.True(t, ok)
		assert.Nil(t, nums)
		assert.False(t, isReject)
	})

	t.Run("approve 1,3", func(t *testing.T) {
		nums, isReject, ok := ParseApprovalCommand("@symphony:opus sync approve 1,3", aliases, models)
		require.True(t, ok)
		assert.Equal(t, []int{1, 3}, nums)
		assert.False(t, isReject)
	})

	t.Run("reject all", func(t *testing.T) {
		nums, isReject, ok := ParseApprovalCommand("@symphony:opus sync reject all", aliases, models)
		require.True(t, ok)
		assert.Nil(t, nums)
		assert.True(t, isReject)
	})

	t.Run("approve single number", func(t *testing.T) {
		nums, isReject, ok := ParseApprovalCommand("@symphony:opus sync approve 2", aliases, models)
		require.True(t, ok)
		assert.Equal(t, []int{2}, nums)
		assert.False(t, isReject)
	})
}

// TestExactApprovalMismatch verifies that malformed templates are rejected.
func TestExactApprovalMismatch(t *testing.T) {
	aliases := []string{"symphony"}
	models := []string{"opus"}

	cases := []struct {
		name string
		body string
	}{
		{"prefix before mention", "prefix @symphony:opus sync approve all"},
		{"multiline", "@symphony:opus sync approve all\nextra line"},
		{"not ascending", "@symphony:opus sync approve 3,1"},
		{"duplicates", "@symphony:opus sync approve 1,1,3"},
		{"unknown sub-command", "@symphony:opus sync foobar"},
		{"wrong model", "@symphony:sonnet sync approve all"},
		{"empty", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, ok := ParseApprovalCommand(tc.body, aliases, models)
			assert.False(t, ok, "expected ok=false for body: %q", tc.body)
		})
	}
}

// TestPartialApproval verifies that only approved points are applied when
// a partial approval command is submitted.
func TestPartialApproval(t *testing.T) {
	// Set up a GitHub API mock that returns the issue body and accepts PATCH.
	var patchedBody string
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{
				Body: "# Title\n\n## 採用方針\n\nOld content 1\n\n## 対応内容\n\nOld content 2\n\n## その他\n\nOld content 3",
			})
		case http.MethodPatch:
			var payload struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				patchedBody = payload.Body
			}
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: patchedBody})
		}
	}))
	defer ghServer.Close()

	poster := &fakeTasksPoster{getIDReply: 7777}
	store := &fakeSyncStore{
		points: []SyncPoint{
			{Num: 1, Section: "採用方針", NewContent: "New content 1"},
			{Num: 2, Section: "対応内容", NewContent: "New content 2"},
			{Num: 3, Section: "その他", NewContent: "New content 3"},
		},
	}

	cfg := syncTestConfig()
	r := &SyncRunner{
		cfg:  cfg,
		home: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, nil
		},
	}

	ev := MentionEvent{
		Thread:   syncTestThread(),
		Body:     "@symphony:opus sync approve 1,3",
		SlashCmd: "sync",
	}

	err := r.Handle(ctx, ev)
	require.NoError(t, err)

	// Points 1 and 3 should be applied; point 2 should remain old.
	assert.Contains(t, patchedBody, "New content 1", "point 1 must be applied")
	assert.NotContains(t, patchedBody, "New content 2", "point 2 must NOT be applied")
	assert.Contains(t, patchedBody, "New content 3", "point 3 must be applied")

	// Proposal should be cleared.
	assert.True(t, store.clearCalled, "proposal should be cleared after apply")
}

// ctx is the background context used by sync tests.
var ctx = context.Background()

// TestSyncEditConflict verifies that a 412 response results in a conflict
// message being posted.
func TestSyncEditConflict(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{
				Body: "## セクション\n\nOld content",
			})
		case http.MethodPatch:
			w.WriteHeader(http.StatusPreconditionFailed)
		}
	}))
	defer ghServer.Close()

	poster := &fakeTasksPoster{getIDReply: 1}
	store := &fakeSyncStore{
		points: []SyncPoint{
			{Num: 1, Section: "セクション", NewContent: "New content"},
		},
	}

	cfg := syncTestConfig()
	r := &SyncRunner{
		cfg:  cfg,
		home: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, nil
		},
	}

	ev := MentionEvent{
		Thread:   syncTestThread(),
		Body:     "@symphony:opus sync approve all",
		SlashCmd: "sync",
	}

	err := r.Handle(ctx, ev)
	require.NoError(t, err)

	// A conflict message should have been posted.
	require.NotEmpty(t, poster.posts)
	found := false
	for _, p := range poster.posts {
		if strings.Contains(p, "編集競合") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected conflict message to be posted; got: %v", poster.posts)
}

// TestReplaceBodySection verifies the section replacement helper.
func TestReplaceBodySection(t *testing.T) {
	body := "## 採用方針\n\nOld content\n\n## 対応内容\n\nOther section"
	result := replaceBodySection(body, "採用方針", "New content")
	assert.Contains(t, result, "New content")
	assert.NotContains(t, result, "Old content")
	assert.Contains(t, result, "## 対応内容")
}

// TestParseSyncPoints verifies Claude output is parsed into SyncPoints.
func TestParseSyncPoints(t *testing.T) {
	output := `=== SYNC POINT 1: 採用方針 ===
Summary: brief description
New content for this section:
---
Updated content here
---
=== END ===

=== SYNC POINT 2: 対応内容 ===
Summary: brief description
New content for this section:
---
Another update
---
=== END ===`

	points := parseSyncPoints(output)
	require.Len(t, points, 2)
	assert.Equal(t, 1, points[0].Num)
	assert.Equal(t, "採用方針", points[0].Section)
	assert.Contains(t, points[0].NewContent, "Updated content here")
	assert.Equal(t, 2, points[1].Num)
	assert.Equal(t, "対応内容", points[1].Section)
}
