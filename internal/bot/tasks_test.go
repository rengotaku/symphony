package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	return &config.Config{
		GHClassicToken: "classic-token",
		BotModels:      map[string]string{"opus": "claude-opus-4-7"},
		StatusTasksID:  "ecacfb03",
	}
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
	store := &fakeTasksStore{lastSeenStatus: cfg.StatusTasksID}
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
	assert.Equal(t, cfg.StatusTasksID, store.setStateStatus)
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
