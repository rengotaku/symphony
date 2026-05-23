package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/contextdoc"
	"symphony/internal/runner"
)

// TestFirstThingRunner_SyncsContextDocsForStandalone verifies that a
// standalone (top-level) issue causes a context directory to be created
// under ~/.symphony/context/<owner>/<repo>/<number>/ on first dispatch,
// the directory is passed to RunBot via ContextDocsDir, and the prompt
// references the context dir path so Claude reads it.
func TestFirstThingRunner_SyncsContextDocsForStandalone(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := req.URL.Path
		switch {
		case strings.HasSuffix(path, "/issues/10"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 10, "title": "solo", "body": "standalone body", "state": "open",
			})
		case strings.Contains(path, "/issues/10/sub_issues"):
			// No sub-issues — return empty array (200) so FetchTree is happy.
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			http.NotFound(w, req)
		}
	}))
	defer ghServer.Close()

	var capturedOpts runner.BotRunOptions
	store := &fakeFirstThingStore{}
	poster := &fakePosterFT{}
	updater := &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing}
	home := t.TempDir()
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           home,
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         poster,
		tokenSource:    stubTokenSource("install-token"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: updater,
		runFn: func(_ context.Context, opts runner.BotRunOptions) (runner.BotRunResult, error) {
			capturedOpts = opts
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	// The runner must have created the context dir on disk for top-level #10.
	wantDir := contextdoc.Dir(home, "owner", "repo", 10)
	if !contextdoc.IndexExists(home, "owner", "repo", 10) {
		t.Errorf("expected _index.md to exist at %s", wantDir)
	}

	// ContextDocsDir was passed to RunBot for the sandbox mount.
	assert.Equal(t, wantDir, capturedOpts.ContextDocsDir,
		"RunBot must receive the context dir so the sandbox can ro-bind it")

	// The prompt must reference the dir so claude reads `_index.md` rather
	// than relying solely on inline injection.
	assert.Contains(t, capturedOpts.Prompt, wantDir,
		"first_thing prompt must reference the context dir path")
	assert.Contains(t, capturedOpts.Prompt, "_index.md",
		"first_thing prompt must point Claude at _index.md")
}

// TestFirstThingRunner_NoOpWhenIndexExists verifies that re-dispatching does
// not overwrite an existing _index.md (the incremental update path is a
// separate Claude run, not first_thing's responsibility).
func TestFirstThingRunner_NoOpWhenIndexExists(t *testing.T) {
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := req.URL.Path
		switch {
		case strings.HasSuffix(path, "/issues/10"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 10, "title": "solo", "body": "x", "state": "open",
			})
		case strings.Contains(path, "/issues/10/sub_issues"):
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			http.NotFound(w, req)
		}
	}))
	defer ghServer.Close()

	home := t.TempDir()
	// Seed an existing index — the sentinel content lets us detect overwrites.
	require.NoError(t, contextdoc.WriteIndex(home, "owner", "repo", 10, []byte("SEEDED")))

	store := &fakeFirstThingStore{}
	r := &FirstThingRunner{
		cfg:            ftTestConfig(),
		home:           home,
		logDir:         t.TempDir(),
		hc:             &http.Client{Transport: &testServerRedirectTransport{server: ghServer}},
		store:          store,
		poster:         &fakePosterFT{},
		tokenSource:    stubTokenSource("install-token"),
		worktrees:      &fakeWorktreeResolverFT{path: t.TempDir()},
		newSessionID:   uuid.NewString,
		projectUpdater: &fakeFirstThingProjectUpdater{currentStatus: config.StatusFirstThing},
		runFn: func(_ context.Context, _ runner.BotRunOptions) (runner.BotRunResult, error) {
			return runner.BotRunResult{Reply: ""}, nil
		},
	}

	require.NoError(t, r.Dispatch(context.Background(), ftTestItem()))

	got, err := os.ReadFile(filepath.Join(contextdoc.Dir(home, "owner", "repo", 10), "_index.md"))
	require.NoError(t, err)
	assert.Equal(t, "SEEDED", string(got),
		"first_thing must not overwrite an existing _index.md on re-dispatch")
}
