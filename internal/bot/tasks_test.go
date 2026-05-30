package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/metrics"
	"symphony/internal/runner"
)

// fakeTasksStore implements TasksStore (thread-level state) for tests.
type fakeTasksStore struct {
	lastSeenStatus string
	tasksCommentID int64
	getErr         error

	setLastSeenCalled bool
	setLastSeenStatus string

	setStateCalled    bool
	setStateStatus    string
	setStateCommentID int64
}

func (f *fakeTasksStore) GetTasksState(_ context.Context, _ ThreadKey) (lastSeenStatus string, tasksCommentID int64, err error) {
	return f.lastSeenStatus, f.tasksCommentID, f.getErr
}

func (f *fakeTasksStore) SetLastSeenStatus(_ context.Context, _ ThreadKey, status string) error {
	f.setLastSeenCalled = true
	f.setLastSeenStatus = status
	return nil
}

func (f *fakeTasksStore) SetTasksState(_ context.Context, _ ThreadKey, lastSeenStatus string, tasksCommentID int64) error {
	f.setStateCalled = true
	f.setStateStatus = lastSeenStatus
	f.setStateCommentID = tasksCommentID
	return nil
}

// fakeTasksMetrics implements TasksMetrics for tests.
type fakeTasksMetrics struct {
	rows      []metrics.Row
	insertErr error
}

func (f *fakeTasksMetrics) Insert(_ context.Context, row metrics.Row) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.rows = append(f.rows, row)
	return nil
}

// fakeTasksPoster records Post and PostGetID calls.
type fakeTasksPoster struct {
	posts      []string
	postErr    error
	getIDReply int64
	getIDErr   error
	getIDCalls []string
}

func (f *fakeTasksPoster) Post(_ context.Context, _ ThreadKey, body string) error {
	f.posts = append(f.posts, body)
	return f.postErr
}

func (f *fakeTasksPoster) PostGetID(_ context.Context, _ ThreadKey, body string) (int64, error) {
	f.getIDCalls = append(f.getIDCalls, body)
	return f.getIDReply, f.getIDErr
}

func tasksTestConfig() *config.Config {
	return func() *config.Config {
		c := &config.Config{}
		c.Set("gh_classic_token", "classic-token")
		c.Set("bot.models", map[string]string{"opus": "claude-opus-4-7"})
		c.Set("status_tasks_id", "ecacfb03")
		return c
	}()
}

func tasksTestItem() Item {
	return Item{
		ProjectItemID:  "PVTI_tasks_001",
		URL:            "https://github.com/owner/repo/issues/20",
		Title:          "Test tasks issue",
		StatusOptionID: "ecacfb03",
		Thread: ThreadKey{
			NameWithOwner: "owner/repo",
			Number:        20,
		},
	}
}

// TestTasksRunner_SilentSkip_WhenAlreadyInTasks verifies that when the item's
// last_seen_status already equals the Tasks status ID, Dispatch returns nil
// without posting any comment or running Claude.
func TestTasksRunner_SilentSkip_WhenAlreadyInTasks(t *testing.T) {
	cfg := tasksTestConfig()
	store := &fakeTasksStore{lastSeenStatus: cfg.GetString("status_tasks_id")}
	poster := &fakeTasksPoster{}

	r := &TasksRunner{
		cfg:          cfg,
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			t.Fatal("runFn must not be called on silent skip")
			return runner.BotRunResult{}, nil
		},
	}

	err := r.Dispatch(context.Background(), tasksTestItem())
	require.NoError(t, err)
	assert.Empty(t, poster.posts, "silent skip must not post any comment")
	assert.Empty(t, poster.getIDCalls, "silent skip must not call PostGetID")
}

// TestTasksRunner_Generates_OnFirstEntry verifies that when last_seen_status is
// empty (first entry), Claude runs, a comment is posted via PostGetID, and
// SetTasksState is called with the returned comment ID.
func TestTasksRunner_Generates_OnFirstEntry(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{
			Number: 20,
			Title:  "Test tasks issue",
			Body:   "implementation body",
		})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{lastSeenStatus: ""}
	metricsStore := &fakeTasksMetrics{}
	poster := &fakeTasksPoster{getIDReply: 9876}

	var capturedPrompt string
	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: metricsStore,
		poster:       poster,
		tokenSource:  stubTokenSource("install-token"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedPrompt = opts.Prompt
			return runner.BotRunResult{Reply: "- [ ] タスク1\n- [ ] タスク2"}, nil
		},
	}

	err := r.Dispatch(context.Background(), tasksTestItem())
	require.NoError(t, err)

	// Progress comment posted before Claude runs.
	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0], "🔄 Tasks 自動生成を開始しました")

	// Result comment posted via PostGetID.
	require.Len(t, poster.getIDCalls, 1)
	assert.Contains(t, poster.getIDCalls[0], tasksCommentHeader)
	assert.Contains(t, poster.getIDCalls[0], "タスク1")

	// SetTasksState called with Tasks status ID and comment ID.
	assert.True(t, store.setStateCalled, "SetTasksState must be called after posting")
	assert.Equal(t, cfg.GetString("status_tasks_id"), store.setStateStatus)
	assert.Equal(t, int64(9876), store.setStateCommentID)

	// Prompt contains the issue body.
	assert.Contains(t, capturedPrompt, "implementation body")

	// Metrics row recorded.
	require.Len(t, metricsStore.rows, 1)
	assert.Equal(t, "PVTI_tasks_001", metricsStore.rows[0].ItemID)
	assert.Equal(t, tasksKind, metricsStore.rows[0].IssueKind)
	assert.Equal(t, "success", metricsStore.rows[0].Status)
}

// TestTasksRunner_Regenerates_OnReentry verifies that when last_seen_status
// differs from Tasks status ID (Discussion → Tasks re-entry), Claude runs again
// and a new Tasks comment is generated.
func TestTasksRunner_Regenerates_OnReentry(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{
			Number: 20,
			Title:  "Test tasks issue",
			Body:   "re-entry body",
		})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{lastSeenStatus: "discussion_status_id", tasksCommentID: 111}
	poster := &fakeTasksPoster{getIDReply: 2222}

	runCount := 0
	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCount++
			return runner.BotRunResult{Reply: "- [ ] 再生成タスク"}, nil
		},
	}

	err := r.Dispatch(context.Background(), tasksTestItem())
	require.NoError(t, err)

	assert.Equal(t, 1, runCount, "Claude must run once on re-entry")
	require.Len(t, poster.getIDCalls, 1)
	assert.Contains(t, poster.getIDCalls[0], "再生成タスク")
	assert.Equal(t, int64(2222), store.setStateCommentID)
}

// TestTasksRunner_RecordStatus_UpdatesLastSeenStatus verifies that RecordStatus
// calls SetLastSeenStatus with the item's current StatusOptionID.
func TestTasksRunner_RecordStatus_UpdatesLastSeenStatus(t *testing.T) {
	store := &fakeTasksStore{}
	r := &TasksRunner{
		cfg:   tasksTestConfig(),
		store: store,
	}

	item := tasksTestItem()
	item.StatusOptionID = "discussion_status_id"

	err := r.RecordStatus(context.Background(), item)
	require.NoError(t, err)

	assert.True(t, store.setLastSeenCalled)
	assert.Equal(t, "discussion_status_id", store.setLastSeenStatus)
}

// TestTasksRunner_RunError_PostsErrorComment verifies that a Claude run error
// triggers an error comment on the issue and returns the error.
func TestTasksRunner_RunError_PostsErrorComment(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{lastSeenStatus: ""}
	metricsStore := &fakeTasksMetrics{}
	poster := &fakeTasksPoster{}

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: metricsStore,
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{}, fmt.Errorf("claude crashed")
		},
	}

	err := r.Dispatch(context.Background(), tasksTestItem())
	require.Error(t, err)

	// Progress comment + error comment posted.
	require.Len(t, poster.posts, 2)
	assert.Contains(t, poster.posts[0], "🔄 Tasks 自動生成を開始しました")
	assert.Contains(t, poster.posts[1], "⚠️ Tasks 生成中にエラー")
	assert.Contains(t, poster.posts[1], "claude crashed")

	// Error run is recorded in metrics.
	require.Len(t, metricsStore.rows, 1)
	assert.Equal(t, "error", metricsStore.rows[0].Status)
}

// TestTasksWarningOnUnsynced verifies that when the issue body has a
// sync-checkpoint marker and there are human comments after it,
// HandleCommand posts a warning without running Claude.
func TestTasksWarningOnUnsynced(t *testing.T) {
	checkpointTS := "2026-05-01T00:00:00Z"
	issueBody := "## Title\n\nBody content.\n<!-- symphony:sync-checkpoint ts=" + checkpointTS + " -->"

	// Two endpoints: GET /issues/:n returns body, GET /issues/:n/comments returns one human comment.
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			return
		}
		if r.Method == http.MethodGet {
			// comments endpoint
			comments := []ghIssueComment{
				{ID: 1, Body: "some comment", User: &commentUser{Login: "alice", Type: "User"}},
			}
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{}
	poster := &fakeTasksPoster{getIDReply: 1}
	runCalled := false

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{Reply: "tasks"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	// Claude must NOT have run.
	assert.False(t, runCalled, "Claude must not run when there are unsynced comments")

	// A warning comment must have been posted.
	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0], "未同期コメント")
}

// TestHandleCommand_SkipSelfMentionInUnsyncCount verifies that when the only
// human comment since the sync-checkpoint is the triggering mention itself,
// no unsynced-comments warning is posted and Claude runs.
func TestHandleCommand_SkipSelfMentionInUnsyncCount(t *testing.T) {
	checkpointTS := "2026-05-01T00:00:00Z"
	issueBody := "## Title\n\nBody.\n<!-- symphony:sync-checkpoint ts=" + checkpointTS + " -->"
	const mentionCommentID = int64(4497997142)

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			return
		}
		if r.Method == http.MethodGet {
			// comments endpoint: only the mention itself after checkpoint
			comments := []ghIssueComment{
				{ID: mentionCommentID, Body: "@symphony:opus tasks", User: &commentUser{Login: "alice", Type: "User"}},
			}
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: 0} // skip body update
	poster := &fakeTasksPoster{getIDReply: 1}
	runCalled := false

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:    ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:      "@symphony:opus tasks",
		SlashCmd:  "tasks",
		CommentID: mentionCommentID,
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	assert.True(t, runCalled, "Claude must run when only unsynced comment is the triggering mention")
	for _, p := range poster.posts {
		assert.NotContains(t, p, "未同期コメント", "no unsynced warning should be posted")
	}
}

// TestHandleCommand_DetectsRealUnsyncedComment verifies that when there is a
// real design comment (other than the triggering mention) after the checkpoint,
// the unsynced-comments warning is still posted.
func TestHandleCommand_DetectsRealUnsyncedComment(t *testing.T) {
	checkpointTS := "2026-05-01T00:00:00Z"
	issueBody := "## Title\n\nBody.\n<!-- symphony:sync-checkpoint ts=" + checkpointTS + " -->"
	const mentionCommentID = int64(4497997142)

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			return
		}
		if r.Method == http.MethodGet {
			// comments endpoint: mention itself + a separate human design comment
			comments := []ghIssueComment{
				{ID: mentionCommentID, Body: "@symphony:opus tasks", User: &commentUser{Login: "alice", Type: "User"}},
				{ID: 9999, Body: "Please add dark mode support.", User: &commentUser{Login: "bob", Type: "User"}},
			}
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{}
	poster := &fakeTasksPoster{getIDReply: 1}
	runCalled := false

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:    ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:      "@symphony:opus tasks",
		SlashCmd:  "tasks",
		CommentID: mentionCommentID,
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	assert.False(t, runCalled, "Claude must not run when there are real unsynced comments")
	require.NotEmpty(t, poster.posts)
	assert.Contains(t, poster.posts[0], "1 件の未同期コメント")
}

// TestTasksForceFlag verifies that with --force the unsynced-comments warning
// is skipped and Claude runs normally.
func TestTasksForceFlag(t *testing.T) {
	checkpointTS := "2026-05-01T00:00:00Z"
	issueBody := "## Title\n\nBody.\n<!-- symphony:sync-checkpoint ts=" + checkpointTS + " -->"

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" {
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			case http.MethodPatch:
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: p.Body})
			}
			return
		}
		// comments endpoint (should not be called with --force)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: 55}
	poster := &fakeTasksPoster{getIDReply: 55}
	runCalled := false

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			runCalled = true
			return runner.BotRunResult{Reply: "- [ ] forced task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks --force",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	assert.True(t, runCalled, "Claude must run when --force flag is present")
}

// TestTasksLinkMarkerUpsert verifies that after running HandleCommand twice,
// the issue body contains exactly one tasks-link marker.
func TestTasksLinkMarkerUpsert(t *testing.T) {
	// Track what body the server holds so the second call reads the updated body.
	currentBody := "## Title\n\nSome body."
	var mu struct{ body string }
	mu.body = currentBody

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" {
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: mu.body})
			case http.MethodPatch:
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				mu.body = p.Body
				_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: p.Body})
			}
			return
		}
		// comments endpoint (no checkpoint, so no comments check)
		_ = json.NewEncoder(w).Encode([]ghIssueComment{})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	commentIDCounter := int64(100)
	store := &fakeTasksStore{}
	poster := &fakeTasksPoster{}
	poster.getIDReply = commentIDCounter

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "- [ ] a task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	// First run.
	store.tasksCommentID = 100
	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	// Second run (body now has the marker from first run).
	store.tasksCommentID = 101
	poster.getIDReply = 101
	err = r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	markerCount := countSubstring(mu.body, "symphony:tasks-link")
	assert.Equal(t, 1, markerCount, "exactly one tasks-link marker must exist after two HandleCommand runs; body:\n%s", mu.body)
}

// TestTasksFromBodyOnly verifies that the prompt passed to Claude contains only
// the issue body and not any comment threads.
func TestTasksFromBodyOnly(t *testing.T) {
	issueBody := "## Implementation plan\n\nDo things A, B, and C."

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" {
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			case http.MethodPatch:
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: p.Body})
			}
			return
		}
		_ = json.NewEncoder(w).Encode([]ghIssueComment{})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: 77}
	poster := &fakeTasksPoster{getIDReply: 77}

	var capturedOpts runner.BotRunOptions
	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedOpts = opts
			return runner.BotRunResult{Reply: "- [ ] task from body"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	// The prompt must contain the issue body.
	assert.Contains(t, capturedOpts.Prompt, "Do things A, B, and C.", "prompt must include issue body")
	// The prompt must NOT contain raw comment noise (no comment API fields).
	assert.NotContains(t, capturedOpts.Prompt, `"created_at"`, "prompt must not include raw comment JSON")
}

// TestTasksRunner_EmptyReply_PostsFallbackMessage verifies that an empty Claude
// reply posts the "could not generate" fallback instead of an empty comment.
func TestTasksRunner_EmptyReply_PostsFallbackMessage(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: "b"})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{lastSeenStatus: ""}
	poster := &fakeTasksPoster{getIDReply: 1}

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), tasksTestItem()))
	require.Len(t, poster.getIDCalls, 1)
	assert.Contains(t, poster.getIDCalls[0], "タスクリストを生成できませんでした")
}

// tasksGHServerWithPatchStatus builds a test server where PATCH /repos/owner/repo/issues/20
// responds with the given HTTP status code, and GET returns the given issueBody.
func tasksGHServerWithPatchStatus(t *testing.T, issueBody string, patchStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" {
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: issueBody})
			case http.MethodPatch:
				w.WriteHeader(patchStatus)
				_, _ = w.Write([]byte(`{"message":"simulated failure"}`))
			}
			return
		}
		// comments endpoint – no sync-checkpoint in body so no comments check needed
		_ = json.NewEncoder(w).Encode([]ghIssueComment{})
	}))
}

// TestTasksHandleCommand_PatchFail_PostsWarnComment verifies that when PatchIssueBody
// fails in runBreakdownWithIssueUpdate, a user-visible WARN comment containing the
// manual-recovery marker template is posted (G1, G2).
func TestTasksHandleCommand_PatchFail_PostsWarnComment(t *testing.T) {
	const commentID = int64(4498400293)
	ghServer := tasksGHServerWithPatchStatus(t, "body", http.StatusBadRequest)
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: commentID}
	poster := &fakeTasksPoster{getIDReply: commentID}

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err, "PatchIssueBody failure must not propagate as an error")

	// Find the failure WARN comment among all Post calls.
	var warnPost string
	for _, p := range poster.posts {
		if strings.Contains(p, "symphony:tasks-link") {
			warnPost = p
			break
		}
	}
	require.NotEmpty(t, warnPost, "expected a WARN comment containing the tasks-link marker; got posts: %v", poster.posts)
	assert.Contains(t, warnPost, "⚠️")
	assert.Contains(t, warnPost, fmt.Sprintf("comment_id=%d", commentID))
	assert.Contains(t, warnPost, "generated_at=")
	assert.Contains(t, warnPost, "model=")
}

// TestTasksHandleCommand_PatchFail_PostFail_ReturnNil verifies that when both
// PatchIssueBody and the failure-notice Post fail, HandleCommand still returns nil
// and does not propagate the error (G3).
func TestTasksHandleCommand_PatchFail_PostFail_ReturnNil(t *testing.T) {
	ghServer := tasksGHServerWithPatchStatus(t, "body", http.StatusInternalServerError)
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: 99}
	poster := &fakeTasksPoster{
		getIDReply: 99,
		postErr:    fmt.Errorf("network error"),
	}

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err, "double failure (patch fail + post fail) must still return nil")
}

// TestTasksHandleCommand_PatchSuccess_NoWarnComment verifies that when PatchIssueBody
// succeeds, no failure WARN comment is posted (regression guard for G1).
func TestTasksHandleCommand_PatchSuccess_NoWarnComment(t *testing.T) {
	var patchedBody string
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/issues/20" {
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(ghIssuePayload{Number: 20, Title: "t", Body: "body"})
			case http.MethodPatch:
				var p struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&p)
				patchedBody = p.Body
				_ = json.NewEncoder(w).Encode(ghIssueBodyPayload{Body: p.Body})
			}
			return
		}
		_ = json.NewEncoder(w).Encode([]ghIssueComment{})
	}))
	defer ghServer.Close()

	cfg := tasksTestConfig()
	store := &fakeTasksStore{tasksCommentID: 42}
	poster := &fakeTasksPoster{getIDReply: 42}

	r := &TasksRunner{
		cfg:    cfg,
		home:   t.TempDir(),
		logDir: t.TempDir(),
		hc: &http.Client{Transport: &testServerRedirectTransport{
			server: ghServer,
		}},
		store:        store,
		metricsStore: &fakeTasksMetrics{},
		poster:       poster,
		tokenSource:  stubTokenSource("tok"),
		newSessionID: uuid.NewString,
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	writeHC := &http.Client{Transport: &testServerRedirectTransport{server: ghServer}}
	ev := MentionEvent{
		Thread:   ThreadKey{NameWithOwner: "owner/repo", Number: 20},
		Body:     "@symphony:opus tasks",
		SlashCmd: "tasks",
	}

	err := r.HandleCommand(context.Background(), ev, writeHC)
	require.NoError(t, err)

	// Patch must have happened.
	assert.NotEmpty(t, patchedBody, "PATCH must be called on success path")

	// No failure WARN comment must exist.
	for _, p := range poster.posts {
		assert.NotContains(t, p, "symphony:tasks-link",
			"no failure WARN comment expected on successful PATCH; got post: %q", p)
	}
}
