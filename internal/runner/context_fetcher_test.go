package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"symphony/internal/config"
)

func TestExtractRefs(t *testing.T) {
	tests := []struct {
		text string
		want []int
	}{
		{"see #42 and #100", []int{42, 100}},
		{"no refs here", nil},
		{"#1 #1 duplicate", []int{1}},
		{"parent: #10\n\nfixes #20", []int{10, 20}},
	}
	for _, tt := range tests {
		got := extractRefs(tt.text)
		if len(got) != len(tt.want) {
			t.Errorf("extractRefs(%q): got %v, want %v", tt.text, got, tt.want)
			continue
		}
		for _, n := range tt.want {
			if _, ok := got[n]; !ok {
				t.Errorf("extractRefs(%q): missing %d in %v", tt.text, n, got)
			}
		}
	}
}

func TestParseLinkNext(t *testing.T) {
	tests := []struct {
		header string
		want   string
	}{
		{
			`<https://api.github.com/issues?page=2>; rel="next", <https://api.github.com/issues?page=5>; rel="last"`,
			"https://api.github.com/issues?page=2",
		},
		{`<https://api.github.com/issues?page=5>; rel="last"`, ""},
		{"", ""},
	}
	for _, tt := range tests {
		got := parseLinkNext(tt.header)
		if got != tt.want {
			t.Errorf("parseLinkNext(%q) = %q, want %q", tt.header, got, tt.want)
		}
	}
}

// defaultCfg returns a RunnerConfig with the package-level defaults for context limits.
func defaultCfg() config.RunnerConfig {
	return config.RunnerConfig{
		ContextCommentLimit:        defaultCommentLimit,
		ContextCommentBodyMaxChars: defaultCommentBodyMaxChars,
		ContextRelatedBodyMaxChars: defaultRelatedBodyMaxChars,
	}
}

func TestBuildContextMarkdown_empty(t *testing.T) {
	got := buildContextMarkdown(nil, 0, nil, nil, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)
	if !strings.Contains(got, "# Issue Context") {
		t.Errorf("missing header in:\n%s", got)
	}
}

func TestBuildContextMarkdown_withData(t *testing.T) {
	comments := []ghComment{
		{Body: "great idea", CreatedAt: "2026-01-01T00:00:00Z"},
	}
	comments[0].User.Login = "alice"

	issues := []ghItem{{Number: 10, Title: "Parent", State: "closed", HTMLURL: "http://x/10", Body: "parent body"}}
	prs := []ghItem{{Number: 20, Title: "Fix it", State: "merged", HTMLURL: "http://x/20", Body: "pr body"}}

	got := buildContextMarkdown(comments, 1, issues, prs, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)

	for _, want := range []string{
		"# Issue Context",
		"@alice",
		"great idea",
		"### #10 Parent",
		"parent body",
		"### PR #20 Fix it",
		"pr body",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("buildContextMarkdown: missing %q in output", want)
		}
	}
}

func TestBuildContextMarkdown_filteredNote(t *testing.T) {
	// totalRealComments > len(comments) means the cap was applied; header must mention the counts.
	c := ghComment{Body: "hello", CreatedAt: "2026-01-01T00:00:00Z"}
	c.User.Login = "alice"
	got := buildContextMarkdown([]ghComment{c, c}, 10, nil, nil, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)
	if !strings.Contains(got, "2") || !strings.Contains(got, "10") {
		t.Errorf("expected filtered-count note with 2/10, got:\n%s", got)
	}
}

func TestBuildContextMarkdown_noFilteredNoteWhenAllFit(t *testing.T) {
	// When totalRealComments == len(comments), the "latest N / total M" note must NOT appear.
	c := ghComment{Body: "hello", CreatedAt: "2026-01-01T00:00:00Z"}
	c.User.Login = "alice"
	got := buildContextMarkdown([]ghComment{c}, 1, nil, nil, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)
	if strings.Contains(got, "最新") {
		t.Errorf("no truncation note expected when all comments fit, got:\n%s", got)
	}
}

func TestBuildContextMarkdown_truncatesLongBody(t *testing.T) {
	long := strings.Repeat("a", defaultCommentBodyMaxChars+100)
	c := ghComment{Body: long, CreatedAt: "2026-01-01T00:00:00Z"}
	c.User.Login = "u"
	got := buildContextMarkdown([]ghComment{c}, 1, nil, nil, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)
	if strings.Contains(got, long) {
		t.Errorf("expected long comment body to be truncated")
	}
	if !strings.Contains(got, "…") {
		t.Errorf("expected truncation marker '…' in output")
	}
}

func TestBuildContextMarkdown_truncatesRelatedBody(t *testing.T) {
	long := strings.Repeat("b", defaultRelatedBodyMaxChars+100)
	issue := ghItem{Number: 5, Title: "T", State: "open", HTMLURL: "http://x/5", Body: long}
	got := buildContextMarkdown(nil, 0, []ghItem{issue}, nil, defaultCommentBodyMaxChars, defaultRelatedBodyMaxChars)
	if strings.Contains(got, long) {
		t.Errorf("expected long related-issue body to be truncated")
	}
	if !strings.Contains(got, "…") {
		t.Errorf("expected truncation marker '…' in output")
	}
}

func TestIsSymphonyAutoComment(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		{"## Symphony 起動\n\n- branch: `feat/x`", true},
		{"## Symphony runner failed\n\n**Exit code:** 1", true},
		{"## Symphony something else", true},
		{"normal comment", false},
		{"# Symphony (no space)", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isSymphonyAutoComment(tt.body); got != tt.want {
			t.Errorf("isSymphonyAutoComment(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
}

func TestFilterComments(t *testing.T) {
	makeComment := func(body string) ghComment {
		return ghComment{Body: body}
	}

	t.Run("removes symphony auto-comments", func(t *testing.T) {
		in := []ghComment{
			makeComment("## Symphony 起動\n- branch: x"),
			makeComment("real comment"),
			makeComment("## Symphony runner failed\n**Exit code:** 1"),
		}
		got := filterComments(in, 10)
		if len(got) != 1 || got[0].Body != "real comment" {
			t.Errorf("expected [real comment], got %v", got)
		}
	})

	t.Run("limits to last N", func(t *testing.T) {
		in := []ghComment{
			makeComment("c1"), makeComment("c2"), makeComment("c3"),
			makeComment("c4"), makeComment("c5"), makeComment("c6"),
		}
		got := filterComments(in, 3)
		if len(got) != 3 {
			t.Fatalf("expected 3, got %d", len(got))
		}
		// Should be the last 3 (newest)
		if got[0].Body != "c4" || got[1].Body != "c5" || got[2].Body != "c6" {
			t.Errorf("expected last 3 comments, got %v", got)
		}
	})

	t.Run("fewer than limit returned as-is", func(t *testing.T) {
		in := []ghComment{makeComment("a"), makeComment("b")}
		got := filterComments(in, 5)
		if len(got) != 2 {
			t.Errorf("expected 2, got %d", len(got))
		}
	})
}

func TestTruncateBody(t *testing.T) {
	t.Run("short string unchanged", func(t *testing.T) {
		s := "hello"
		if truncateBody(s, 10) != s {
			t.Error("short string should not be truncated")
		}
	})
	t.Run("long string truncated with ellipsis", func(t *testing.T) {
		s := strings.Repeat("x", 20)
		got := truncateBody(s, 10)
		if got != strings.Repeat("x", 10)+"…" {
			t.Errorf("unexpected truncation: %q", got)
		}
	})
	t.Run("exact length not truncated", func(t *testing.T) {
		s := strings.Repeat("x", 10)
		if truncateBody(s, 10) != s {
			t.Error("exact-length string should not be truncated")
		}
	})
	t.Run("multi-byte characters counted by rune", func(t *testing.T) {
		// "あ" is 3 bytes; 5 runes should not be corrupted by byte slicing.
		s := strings.Repeat("あ", 10)
		got := truncateBody(s, 5)
		want := strings.Repeat("あ", 5) + "…"
		if got != want {
			t.Errorf("multi-byte truncation: got %q, want %q", got, want)
		}
		// Result must be valid UTF-8.
		for i, r := range got {
			if r == '�' {
				t.Errorf("invalid UTF-8 rune at byte position %d", i)
			}
		}
	})
}

func TestContextFetcher_WriteContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/issues/42/comments"):
			comments := []ghComment{{Body: "relates to #10", CreatedAt: "2026-01-01T00:00:00Z"}}
			comments[0].User.Login = "bob"
			_ = json.NewEncoder(w).Encode(comments)
		case strings.Contains(r.URL.Path, "/issues/10"):
			item := ghItem{Number: 10, Title: "Parent issue", Body: "body10", HTMLURL: "http://x/10", State: "closed"}
			_ = json.NewEncoder(w).Encode(item)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := &contextFetcher{
		client:  &http.Client{},
		baseURL: srv.URL,
	}

	path, err := f.WriteContext(context.Background(), "owner", "repo", 42, "body with #10 ref", defaultCfg())
	if err != nil {
		t.Fatalf("WriteContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read context file: %v", err)
	}
	got := string(content)

	for _, want := range []string{
		"# Issue Context",
		"@bob",
		"relates to #10",
		"Parent issue",
		"body10",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WriteContext output missing %q", want)
		}
	}
}

// TestRunner_ImplPhase_PromptOmitsHistory verifies that WriteImplContext
// produces a context file containing only the Tasks comment and NOT any
// past discussion comments (#175 DoD: "prompt に過去コメント grep が含まれないこと").
func TestRunner_ImplPhase_PromptOmitsHistory(t *testing.T) {
	const tasksCommentID = 999
	const tasksBody = "- [ ] Implement feature A\n- [ ] Write tests"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the specific tasks comment endpoint should be called.
		if strings.HasSuffix(r.URL.Path, fmt.Sprintf("/issues/comments/%d", tasksCommentID)) {
			c := ghComment{Body: tasksBody}
			c.User.Login = "symphony-bot"
			_ = json.NewEncoder(w).Encode(c)
			return
		}
		// Any other endpoint (e.g. /issues/42/comments) must not be called.
		http.Error(w, "unexpected endpoint: "+r.URL.Path, http.StatusBadRequest)
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}

	issueBody := fmt.Sprintf("issue body\n\n<!-- symphony:tasks-link comment_id=%d generated_at=2026-01-01T00:00:00Z model=opus -->", tasksCommentID)

	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 42, issueBody, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read impl context file: %v", err)
	}
	got := string(content)

	// Must contain the Tasks comment.
	if !strings.Contains(got, tasksBody) {
		t.Errorf("WriteImplContext: missing tasks body in:\n%s", got)
	}
	if !strings.Contains(got, "## Tasks") {
		t.Errorf("WriteImplContext: missing '## Tasks' section in:\n%s", got)
	}
	// Must NOT contain past discussion comment history.
	if strings.Contains(got, "Issue コメント") {
		t.Errorf("WriteImplContext: must not include discussion history ('Issue コメント') in:\n%s", got)
	}
	if strings.Contains(got, "関連 Issue") {
		t.Errorf("WriteImplContext: must not include related issues ('関連 Issue') in:\n%s", got)
	}
}

// TestWriteImplContext_NoMarkerFails verifies that WriteImplContext returns an
// error when no tasks-link marker is present in the issue body (#175).
func TestWriteImplContext_NoMarkerFails(t *testing.T) {
	f := &contextFetcher{client: &http.Client{}, baseURL: "http://unused.invalid"}
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 1, "no marker here", defaultCfg())
	if err == nil {
		t.Fatal("expected error when no tasks-link marker is present")
	}
	if !strings.Contains(err.Error(), "tasks-link marker") {
		t.Errorf("error should mention 'tasks-link marker', got: %v", err)
	}
}

// TestWriteImplContext_NoMarkerReturnsErrNoTasksLinkMarker verifies that the
// "no marker" failure surfaces ErrNoTasksLinkMarker via errors.Is, so the
// runner can route it to the dedicated `tasks_marker_missing` stage instead
// of the generic `context_fetch` stage (which falsely promises auto-retry).
func TestWriteImplContext_NoMarkerReturnsErrNoTasksLinkMarker(t *testing.T) {
	f := &contextFetcher{client: &http.Client{}, baseURL: "http://unused.invalid"}
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 1, "no marker here", defaultCfg())
	if err == nil {
		t.Fatal("expected error when no tasks-link marker is present")
	}
	if !errors.Is(err, ErrNoTasksLinkMarker) {
		t.Errorf("expected errors.Is(err, ErrNoTasksLinkMarker)=true, got: %v", err)
	}
}

// mockSelfDeclarer is an injectable SelfDeclareRunner for tests. It records
// the model alias used and returns a configured reply or error.
type mockSelfDeclarer struct {
	reply      string
	err        error
	calledWith string // model alias passed to Generate
}

func (m *mockSelfDeclarer) Generate(_ context.Context, _ string, modelAlias string) (string, error) {
	m.calledWith = modelAlias
	return m.reply, m.err
}

// TestWriteImplContext_SkipTasksFromBody verifies that when the issue body has
// the skip-tasks marker, WriteImplContext embeds the body (with the marker
// stripped) and the self-declared tasks into the context file (#485).
func TestWriteImplContext_SkipTasksFromBody(t *testing.T) {
	// The self-declare phase must fetch comments for Q&A detection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/issues/42/comments") {
			// No comments → Q&A absent → sonnet path
			_ = json.NewEncoder(w).Encode([]ghComment{})
			return
		}
		t.Errorf("unexpected GitHub API call: %s", r.URL.Path)
		http.Error(w, "unexpected endpoint: "+r.URL.Path, http.StatusBadRequest)
	}))
	defer srv.Close()

	const selfDeclaredTasksReply = "## Goal（仕様）\n- **G1**: spec\n\n## タスクリスト\n\n### Phase 1 _(→ G1)_\n- [ ] implement it\n"
	sd := &mockSelfDeclarer{reply: selfDeclaredTasksReply}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	issueBody := "Implement feature X.\n\n## Background\nFoo bar.\n\n<!-- symphony:skip-tasks -->"

	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 42, issueBody, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read impl context file: %v", err)
	}
	got := string(content)

	if !strings.Contains(got, "# Issue Context (Impl Phase, skip-tasks)") {
		t.Errorf("WriteImplContext: missing skip-tasks header in:\n%s", got)
	}
	if !strings.Contains(got, "Implement feature X.") {
		t.Errorf("WriteImplContext: missing body spec in:\n%s", got)
	}
	if strings.Contains(got, "symphony:skip-tasks") {
		t.Errorf("WriteImplContext: marker should be stripped from rendered body in:\n%s", got)
	}
	if strings.Contains(got, "## Tasks\n") {
		t.Errorf("WriteImplContext: must NOT include tasks-link '## Tasks' header in:\n%s", got)
	}
	if !strings.Contains(got, "## Self-declared Tasks") {
		t.Errorf("WriteImplContext: missing '## Self-declared Tasks' section in:\n%s", got)
	}
	if !strings.Contains(got, "- [ ] implement it") {
		t.Errorf("WriteImplContext: missing self-declared task item in:\n%s", got)
	}
	// No Q&A → sonnet should be selected
	if sd.calledWith != "sonnet" {
		t.Errorf("expected model 'sonnet' (no Q&A), got %q", sd.calledWith)
	}
}

// TestWriteImplContext_SkipTasksEmptyBody verifies that when the issue body
// contains only the skip-tasks marker (nothing else), WriteImplContext returns
// ErrEmptyIssueBody so the runner can surface a user-actionable comment
// instead of forwarding empty content to claude (#206 Phase 2).
func TestWriteImplContext_SkipTasksEmptyBody(t *testing.T) {
	f := &contextFetcher{client: &http.Client{}, baseURL: "http://unused.invalid"}

	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 1,
		"<!-- symphony:skip-tasks -->", defaultCfg())
	if err == nil {
		t.Fatal("expected ErrEmptyIssueBody when only the marker is present")
	}
	if !errors.Is(err, ErrEmptyIssueBody) {
		t.Errorf("expected errors.Is(err, ErrEmptyIssueBody)=true, got: %v", err)
	}
}

// TestWriteImplContext_TasksLinkWinsOverSkipTasks verifies the precedence rule:
// when both markers are present, the explicit tasks-link comment is used and
// the skip-tasks fast path is ignored. This protects users from accidentally
// regressing to body-based impl after a real Tasks comment has been generated.
func TestWriteImplContext_TasksLinkWinsOverSkipTasks(t *testing.T) {
	const tasksCommentID = 555
	const tasksBody = "- [ ] curated task"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, fmt.Sprintf("/issues/comments/%d", tasksCommentID)) {
			c := ghComment{Body: tasksBody}
			c.User.Login = "symphony-bot"
			_ = json.NewEncoder(w).Encode(c)
			return
		}
		http.Error(w, "unexpected endpoint: "+r.URL.Path, http.StatusBadRequest)
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}

	issueBody := "Some discussion notes.\n\n" +
		fmt.Sprintf("<!-- symphony:tasks-link comment_id=%d generated_at=2026-01-01T00:00:00Z model=opus -->\n", tasksCommentID) +
		"<!-- symphony:skip-tasks -->"

	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 7, issueBody, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read impl context file: %v", err)
	}
	got := string(content)

	if !strings.Contains(got, tasksBody) {
		t.Errorf("expected tasks-link comment to win (body contains %q); got:\n%s", tasksBody, got)
	}
	if !strings.Contains(got, "## Tasks") {
		t.Errorf("expected '## Tasks' header from tasks-link path; got:\n%s", got)
	}
	if strings.Contains(got, "# Issue Context (Impl Phase, skip-tasks)") {
		t.Errorf("skip-tasks rendering must NOT be used when tasks-link is present; got:\n%s", got)
	}
}

// ── B-2 ルール: isBotLogin / fetchHumanComments ─────────────────────────────

func TestIsBotLogin(t *testing.T) {
	tests := []struct {
		login string
		want  bool
	}{
		{"symphony-bot-acme", true},
		{"symphony-bot-acme[bot]", true},
		{"symphony-bot-", true},
		{"alice", false},
		{"symphony", false},
		{"symphony_bot", false},
		{"", false},
	}
	for _, tt := range tests {
		got := isBotLogin(tt.login)
		if got != tt.want {
			t.Errorf("isBotLogin(%q) = %v, want %v", tt.login, got, tt.want)
		}
	}
}

func TestFetchHumanComments_BotOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c1 := ghComment{Body: "bot comment"}
		c1.User.Login = "symphony-bot-rengotaku"
		c2 := ghComment{Body: "another bot"}
		c2.User.Login = "symphony-bot-acme[bot]"
		_ = json.NewEncoder(w).Encode([]ghComment{c1, c2})
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}
	got, err := f.fetchHumanComments(context.Background(), "owner", "repo", 1)
	if err != nil {
		t.Fatalf("fetchHumanComments: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 human comments (all bot), got %d", len(got))
	}
}

func TestFetchHumanComments_HumanOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := ghComment{Body: "human comment"}
		c.User.Login = "alice"
		_ = json.NewEncoder(w).Encode([]ghComment{c})
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}
	got, err := f.fetchHumanComments(context.Background(), "owner", "repo", 1)
	if err != nil {
		t.Fatalf("fetchHumanComments: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("expected 1 human comment, got %d", len(got))
	}
}

func TestFetchHumanComments_Mixed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		botC := ghComment{Body: "## Symphony 起動"}
		botC.User.Login = "symphony-bot-rengotaku"
		h1 := ghComment{Body: "human 1"}
		h1.User.Login = "alice"
		h2 := ghComment{Body: "human 2"}
		h2.User.Login = "bob"
		_ = json.NewEncoder(w).Encode([]ghComment{botC, h1, botC, h2})
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}
	got, err := f.fetchHumanComments(context.Background(), "owner", "repo", 1)
	if err != nil {
		t.Fatalf("fetchHumanComments: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("expected 2 human comments, got %d: %v", len(got), got)
	}
}

// ── モデル選択（opus vs sonnet）──────────────────────────────────────────────

func TestWriteImplContext_SelfDeclare_OpusWhenQAExists(t *testing.T) {
	const tasks = "- [ ] implement feature\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/issues/5/comments") {
			c := ghComment{Body: "Q&A comment from human"}
			c.User.Login = "alice"
			_ = json.NewEncoder(w).Encode([]ghComment{c})
			return
		}
		t.Errorf("unexpected endpoint: %s", r.URL.Path)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer srv.Close()

	sd := &mockSelfDeclarer{reply: tasks}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	body := "Do something.\n\n<!-- symphony:skip-tasks -->"
	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 5, body, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	if sd.calledWith != "opus" {
		t.Errorf("expected model 'opus' (Q&A present), got %q", sd.calledWith)
	}
}

func TestWriteImplContext_SelfDeclare_SonnetWhenNoQA(t *testing.T) {
	const tasks = "- [ ] implement feature\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/issues/6/comments") {
			_ = json.NewEncoder(w).Encode([]ghComment{}) // no Q&A
			return
		}
		t.Errorf("unexpected endpoint: %s", r.URL.Path)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer srv.Close()

	sd := &mockSelfDeclarer{reply: tasks}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	body := "Do something.\n\n<!-- symphony:skip-tasks -->"
	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 6, body, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	if sd.calledWith != "sonnet" {
		t.Errorf("expected model 'sonnet' (no Q&A), got %q", sd.calledWith)
	}
}

// ── A-1〜A-4 失敗ケース ──────────────────────────────────────────────────────

// A-1: issue 本文が空 → ErrEmptyIssueBody (既存テスト TestWriteImplContext_SkipTasksEmptyBody で確認済み)

// A-2: モデルが空文字を返す → ErrSelfDeclareFailed
func TestWriteImplContext_SelfDeclare_A2_EmptyResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghComment{})
	}))
	defer srv.Close()

	sd := &mockSelfDeclarer{reply: ""} // empty response
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	body := "Some spec.\n\n<!-- symphony:skip-tasks -->"
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 1, body, defaultCfg())
	if err == nil {
		t.Fatal("expected ErrSelfDeclareFailed for empty response")
	}
	if !errors.Is(err, ErrSelfDeclareFailed) {
		t.Errorf("expected errors.Is(err, ErrSelfDeclareFailed)=true, got: %v", err)
	}
}

// A-3: モデルが API エラー → ErrSelfDeclareFailed
func TestWriteImplContext_SelfDeclare_A3_APIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghComment{})
	}))
	defer srv.Close()

	sd := &mockSelfDeclarer{err: fmt.Errorf("rate limit exceeded")}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	body := "Some spec.\n\n<!-- symphony:skip-tasks -->"
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 2, body, defaultCfg())
	if err == nil {
		t.Fatal("expected ErrSelfDeclareFailed for API error")
	}
	if !errors.Is(err, ErrSelfDeclareFailed) {
		t.Errorf("expected errors.Is(err, ErrSelfDeclareFailed)=true, got: %v", err)
	}
}

// A-4: モデルが Tasks 0 件のレスポンス → ErrSelfDeclareFailed
func TestWriteImplContext_SelfDeclare_A4_NoTaskItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghComment{})
	}))
	defer srv.Close()

	// Response without any "- [ ]" checkbox
	sd := &mockSelfDeclarer{reply: "Just some text without any task checkboxes.\n\nNo tasks here."}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	body := "Some spec.\n\n<!-- symphony:skip-tasks -->"
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 3, body, defaultCfg())
	if err == nil {
		t.Fatal("expected ErrSelfDeclareFailed for response with 0 task items")
	}
	if !errors.Is(err, ErrSelfDeclareFailed) {
		t.Errorf("expected errors.Is(err, ErrSelfDeclareFailed)=true, got: %v", err)
	}
}

// nil selfDeclarer → ErrSelfDeclareFailed
func TestWriteImplContext_SelfDeclare_NilRunner(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]ghComment{})
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL} // no selfDeclarer

	body := "Some spec.\n\n<!-- symphony:skip-tasks -->"
	_, err := f.WriteImplContext(context.Background(), "owner", "repo", 4, body, defaultCfg())
	if err == nil {
		t.Fatal("expected ErrSelfDeclareFailed when selfDeclarer is nil")
	}
	if !errors.Is(err, ErrSelfDeclareFailed) {
		t.Errorf("expected errors.Is(err, ErrSelfDeclareFailed)=true, got: %v", err)
	}
}

// 成功パス: context.md に ## Self-declared Tasks が埋め込まれること
func TestWriteImplContext_SelfDeclare_Success_EmbedsTasks(t *testing.T) {
	const qaComment = "Please handle edge case X"
	const taskReply = "## Goal（仕様）\n- **G1**: do X\n\n## タスクリスト\n\n### Phase 1 _(→ G1)_\n- [ ] step 1\n- [ ] step 2\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/issues/10/comments") {
			c := ghComment{Body: qaComment}
			c.User.Login = "alice"
			_ = json.NewEncoder(w).Encode([]ghComment{c})
			return
		}
		t.Errorf("unexpected endpoint: %s", r.URL.Path)
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer srv.Close()

	sd := &mockSelfDeclarer{reply: taskReply}
	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL, selfDeclarer: sd}

	issueBody := "Build feature Y.\n\n<!-- symphony:skip-tasks -->"
	path, err := f.WriteImplContext(context.Background(), "owner", "repo", 10, issueBody, defaultCfg())
	if err != nil {
		t.Fatalf("WriteImplContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read context file: %v", err)
	}
	got := string(raw)

	if !strings.Contains(got, "## Self-declared Tasks") {
		t.Errorf("missing '## Self-declared Tasks' section in:\n%s", got)
	}
	if !strings.Contains(got, "- [ ] step 1") {
		t.Errorf("missing task item '- [ ] step 1' in:\n%s", got)
	}
	// Q&A あり → opus
	if sd.calledWith != "opus" {
		t.Errorf("expected model 'opus' for Q&A path, got %q", sd.calledWith)
	}
	// 生の Q&A コメントは context.md に embed しない
	if strings.Contains(got, qaComment) {
		t.Errorf("raw Q&A comment must NOT be embedded in context.md; got:\n%s", got)
	}
}

// ── hasTaskItems ─────────────────────────────────────────────────────────────

func TestHasTaskItems(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{"- [ ] do something", true},
		{"  - [ ] indented task", true},
		{"- [x] already done", false},
		{"no tasks here", false},
		{"", false},
		{"## Header\n\n- [ ] first task\n- [ ] second\n", true},
	}
	for _, tt := range tests {
		got := hasTaskItems(tt.text)
		if got != tt.want {
			t.Errorf("hasTaskItems(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestFetchAll_pagination(t *testing.T) {
	page := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page++
		if page == 1 {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2>; rel="next"`, srv.URL, r.URL.Path))
			_ = json.NewEncoder(w).Encode([]ghComment{{Body: "page1"}})
		} else {
			_ = json.NewEncoder(w).Encode([]ghComment{{Body: "page2"}})
		}
	}))
	defer srv.Close()

	got, err := fetchAll[ghComment](context.Background(), &http.Client{}, srv.URL+"/issues/1/comments")
	if err != nil {
		t.Fatalf("fetchAll: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 comments from pagination, got %d", len(got))
	}
	if got[0].Body != "page1" || got[1].Body != "page2" {
		t.Errorf("unexpected bodies: %v", got)
	}
}

func TestContextFetcher_WriteContext_selfRefExcluded(t *testing.T) {
	// Issue body references itself (#42); the fetcher must not fetch issue 42 again.
	fetchedNumbers := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchedNumbers[r.URL.Path] = true
		switch {
		case strings.Contains(r.URL.Path, "/issues/42/comments"):
			_ = json.NewEncoder(w).Encode([]ghComment{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := &contextFetcher{client: &http.Client{}, baseURL: srv.URL}
	path, err := f.WriteContext(context.Background(), "owner", "repo", 42, "self ref #42", defaultCfg())
	if err != nil {
		t.Fatalf("WriteContext: %v", err)
	}
	defer func() { _ = os.Remove(path) }()

	// Only the comments endpoint should have been hit; /issues/42 itself must not.
	for p := range fetchedNumbers {
		if p == "/repos/owner/repo/issues/42" {
			t.Errorf("self-reference should be excluded, but /issues/42 was fetched")
		}
	}
}
