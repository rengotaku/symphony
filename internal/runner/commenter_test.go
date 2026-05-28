package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFormatReplyTo_prependsHeaderWhenURLSet(t *testing.T) {
	url := "https://github.com/owner/repo/issues/42#issuecomment-999"
	body := "本文"
	got := FormatReplyTo(body, url)
	if got != "> 返信先: "+url+"\n\n"+body {
		t.Errorf("unexpected body:\n%s", got)
	}
}

func TestFormatReplyTo_returnsBodyUnchangedWhenURLEmpty(t *testing.T) {
	body := "本文"
	got := FormatReplyTo(body, "")
	if got != body {
		t.Errorf("expected unchanged body, got:\n%s", got)
	}
}

func TestFormatReplyTo_startsWithBlockquote(t *testing.T) {
	got := FormatReplyTo("body", "https://example.com")
	if !strings.HasPrefix(got, "> 返信先: ") {
		t.Errorf("expected blockquote prefix, got:\n%s", got)
	}
}

func TestFormatReplyTo_blankLineBetweenHeaderAndBody(t *testing.T) {
	got := FormatReplyTo("my body", "https://example.com")
	lines := strings.Split(got, "\n")
	// lines[0] = "> 返信先: ..."
	// lines[1] = ""  (blank)
	// lines[2] = "my body"
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 lines, got %d: %q", len(lines), got)
	}
	if lines[1] != "" {
		t.Errorf("expected blank line after header, got %q", lines[1])
	}
	if lines[2] != "my body" {
		t.Errorf("expected original body at line 3, got %q", lines[2])
	}
}

func TestFormatStartComment(t *testing.T) {
	body := formatStartComment("feat/issue-99-211da21c")

	if !strings.Contains(body, "## Symphony 起動") {
		t.Errorf("expected heading in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "feat/issue-99-211da21c") {
		t.Errorf("expected branch name in comment, got:\n%s", body)
	}
	if strings.Contains(body, "worktree") {
		t.Errorf("expected no worktree path in comment, got:\n%s", body)
	}
}

func TestFormatFailureComment(t *testing.T) {
	body := formatFailureComment(137, killCauseRuntime, nil, 0, 1, 2, 0)

	if !strings.Contains(body, "Exit code: `137`") {
		t.Errorf("expected exit code in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "Cause: `runtime_error`") {
		t.Errorf("expected cause in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "Files modified: `0`") {
		t.Errorf("expected files modified in comment, got:\n%s", body)
	}
	if strings.Contains(body, "/home/") {
		t.Errorf("expected no home path in comment, got:\n%s", body)
	}
	if strings.Contains(body, "Log tail") {
		t.Errorf("expected no log tail section in comment, got:\n%s", body)
	}
	if strings.Contains(body, "Proxy が拒否したドメイン") {
		t.Errorf("expected no proxy section in comment, got:\n%s", body)
	}
	if strings.Contains(body, "Diagnostics") {
		t.Errorf("expected no diagnostics section in comment, got:\n%s", body)
	}
}

func TestFormatFailureComment_includesRateLimitWaits(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:01:00"),
			ResetsAt:      mustParseTime("15:06:00"),
			RateLimitType: "token_limit",
			Status:        "rejected",
			WaitSec:       300,
		},
	}
	body := formatFailureComment(1, killCauseRuntime, waits, 0, 1, 2, 0)
	if !strings.Contains(body, "### Rate Limit 待機") {
		t.Errorf("expected rate limit section, got:\n%s", body)
	}
	if !strings.Contains(body, "token_limit") {
		t.Errorf("expected rate limit type, got:\n%s", body)
	}
}

// allowed / allowed_warning は API 通過中の情報通知。"待機 N 秒" は誤解を招くので
// "Rate Limit 通知" の見出しで status を併記する。
func TestFormatRateLimitSection_allowedShowsAsNotification(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:02:26"),
			ResetsAt:      mustParseTime("15:10:00"),
			RateLimitType: "five_hour",
			Status:        "allowed",
			WaitSec:       453,
		},
	}
	got := formatRateLimitSection(waits)
	if !strings.Contains(got, "### Rate Limit 通知") {
		t.Errorf("expected '### Rate Limit 通知' heading for allowed status, got:\n%s", got)
	}
	if strings.Contains(got, "### Rate Limit 待機") {
		t.Errorf("expected no '待機' heading for allowed status, got:\n%s", got)
	}
	if strings.Contains(got, "待機 453") {
		t.Errorf("expected no '待機 N 秒' for allowed status (misleading), got:\n%s", got)
	}
	if !strings.Contains(got, "status=allowed") {
		t.Errorf("expected status=allowed annotation, got:\n%s", got)
	}
	if !strings.Contains(got, "five_hour") {
		t.Errorf("expected rate limit type, got:\n%s", got)
	}
}

func TestFormatRateLimitSection_allowedWarningShowsAsNotification(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:02:26"),
			ResetsAt:      mustParseTime("15:10:00"),
			RateLimitType: "five_hour",
			Status:        "allowed_warning",
			WaitSec:       453,
		},
	}
	got := formatRateLimitSection(waits)
	if !strings.Contains(got, "### Rate Limit 通知") {
		t.Errorf("expected '### Rate Limit 通知' heading for allowed_warning, got:\n%s", got)
	}
	if !strings.Contains(got, "status=allowed_warning") {
		t.Errorf("expected status=allowed_warning annotation, got:\n%s", got)
	}
}

func TestFormatRateLimitSection_rejectedShowsAsWait(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:02:26"),
			ResetsAt:      mustParseTime("15:06:00"),
			RateLimitType: "one_minute",
			Status:        "rejected",
			WaitSec:       213,
		},
	}
	got := formatRateLimitSection(waits)
	if !strings.Contains(got, "### Rate Limit 待機") {
		t.Errorf("expected '### Rate Limit 待機' heading for rejected, got:\n%s", got)
	}
	if !strings.Contains(got, "待機 213 秒") {
		t.Errorf("expected '待機 213 秒' for rejected, got:\n%s", got)
	}
}

// 通知と待機が混在する場合は両方のセクションが並ぶ。
func TestFormatRateLimitSection_mixedShowsBothSections(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:02:26"),
			ResetsAt:      mustParseTime("15:10:00"),
			RateLimitType: "five_hour",
			Status:        "allowed",
			WaitSec:       453,
		},
		{
			DetectedAt:    mustParseTime("15:05:00"),
			ResetsAt:      mustParseTime("15:08:00"),
			RateLimitType: "one_minute",
			Status:        "rejected",
			WaitSec:       180,
		},
	}
	got := formatRateLimitSection(waits)
	if !strings.Contains(got, "### Rate Limit 待機") {
		t.Errorf("expected '### Rate Limit 待機' heading, got:\n%s", got)
	}
	if !strings.Contains(got, "### Rate Limit 通知") {
		t.Errorf("expected '### Rate Limit 通知' heading, got:\n%s", got)
	}
	if !strings.Contains(got, "status=allowed") {
		t.Errorf("expected status=allowed annotation in 通知 section, got:\n%s", got)
	}
	if !strings.Contains(got, "待機 180 秒") {
		t.Errorf("expected '待機 180 秒' in 待機 section, got:\n%s", got)
	}
}

// 空 status (古い経路など) は notification 扱い (fail-safe)。
func TestFormatRateLimitSection_emptyStatusTreatedAsNotification(t *testing.T) {
	waits := []rateLimitWait{
		{
			DetectedAt:    mustParseTime("15:02:26"),
			ResetsAt:      mustParseTime("15:10:00"),
			RateLimitType: "five_hour",
			Status:        "",
			WaitSec:       453,
		},
	}
	got := formatRateLimitSection(waits)
	if strings.Contains(got, "### Rate Limit 待機") {
		t.Errorf("expected no '待機' heading for empty status (fail-safe), got:\n%s", got)
	}
	if !strings.Contains(got, "### Rate Limit 通知") {
		t.Errorf("expected '通知' heading for empty status, got:\n%s", got)
	}
}

func TestFormatRateLimitSection_emptyReturnsBlank(t *testing.T) {
	if got := formatRateLimitSection(nil); got != "" {
		t.Errorf("expected empty string for nil input, got %q", got)
	}
	if got := formatRateLimitSection([]rateLimitWait{}); got != "" {
		t.Errorf("expected empty string for empty slice, got %q", got)
	}
}

func TestFormatWarningComment(t *testing.T) {
	prURL := "https://github.com/owner/repo/pull/99"
	msg := "PR の closingIssuesReferences が空です。手動で `Closes #N` を追記してください。"
	body := formatWarningComment(prURL, msg)

	if !strings.Contains(body, "## Symphony 警告") {
		t.Errorf("expected heading in comment, got:\n%s", body)
	}
	if !strings.Contains(body, prURL) {
		t.Errorf("expected PR URL in comment, got:\n%s", body)
	}
	if !strings.Contains(body, msg) {
		t.Errorf("expected message in comment, got:\n%s", body)
	}
}

func TestFormatDirtyQAWorktreeComment(t *testing.T) {
	paths := []string{"/workspace/repo/repo--feat-issue-7-deadbeef", "/workspace/repo/repo--feat-issue-7-cafebabe"}
	body := formatDirtyQAWorktreeComment(paths)

	if !strings.Contains(body, "⚠️") {
		t.Errorf("expected warning emoji in comment, got:\n%s", body)
	}
	if !strings.Contains(body, paths[0]) {
		t.Errorf("expected first path in comment, got:\n%s", body)
	}
	if !strings.Contains(body, paths[1]) {
		t.Errorf("expected second path in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "impl を続行") {
		t.Errorf("expected continuation message in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "git add / git commit") {
		t.Errorf("expected git guidance in comment, got:\n%s", body)
	}
}

func TestIssueCommenter_PostComment(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/issues/42/comments") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "bearer ") {
			t.Errorf("missing bearer token, got %q", auth)
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]string
		_ = json.Unmarshal(b, &m)
		gotBody = m["body"]
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	// Override the commenter to use test server
	c := &issueCommenter{
		client: &http.Client{
			Transport: &bearerTransport{token: "test-token", base: http.DefaultTransport},
		},
	}
	// Patch URL via a round-tripper that rewrites to test server
	c.client.Transport = rewriteTransport{base: c.client.Transport, target: srv.URL}

	err := c.postComment(context.Background(), "owner", "repo", 42, "hello")
	if err != nil {
		t.Fatalf("postComment: %v", err)
	}
	if gotBody != "hello" {
		t.Errorf("expected body %q, got %q", "hello", gotBody)
	}
}

func TestPostComment_leakGuardBlocksRequest(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	c := &issueCommenter{
		client: &http.Client{
			Transport: rewriteTransport{base: http.DefaultTransport, target: srv.URL},
		},
	}

	leaky := "Error: open /home/takuya/.config/symphony/logs/x.log: no such file"
	err := c.postComment(context.Background(), "owner", "repo", 1, leaky)
	if err == nil {
		t.Fatal("expected error from leak guard, got nil")
	}
	if !strings.Contains(err.Error(), "comment leak guard") {
		t.Errorf("expected 'comment leak guard' in error, got: %v", err)
	}
	if called {
		t.Error("expected HTTP request to be blocked by leak guard, but server was called")
	}
}

func TestAssertNoLeak(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"clean body", "## Symphony runner failed\n- Exit code: `1`", false},
		{"absolute home path", "open /home/takuya/.config: no such file", true},
		{"Workspace path", "path: ~/Workspace/repo/repo--feat", true},
		{".ssh reference", "cp ~/.ssh/id_rsa /tmp/key", true},
		// #269: env var names by themselves are legitimate discussion topics
		// (issue/PR threads talk about which token to set) and must pass.
		{"bare env var name", "set GH_CLASSIC_TOKEN to authenticate", false},
		{"env var name with PATH suffix", "SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH is missing", false},
		{"env var name in markdown code", "`SYMPHONY_SANDBOX_BOT_PAT` を設定する", false},
		{"shell ref to env var", "GH_TOKEN=$SYMPHONY_SANDBOX_BOT_PAT", false},
		{"placeholder value after =", "set GH_CLASSIC_TOKEN=...", false},
		// KEY=value with a realistic-looking value still blocks.
		{"env var with real value", "GH_TOKEN=ghp_FjPLAi9xQ7K1abcdef", true},
		{"env var with quoted value", `export FOO_SECRET="abcdef123456"`, true},
		{"env var with colon real value", "MY_API_KEY: abcdef123456789", true},
		// Known secret prefixes match standalone (no env var context).
		{"github server token prefix", "token ghs_FjPLAi9xQ7K1abcdefgh exposed", true},
		{"github personal token prefix", "token ghp_FjPLAi9xQ7K1abcdefgh exposed", true},
		{"github fine-grained pat prefix", "token github_pat_11ABCDEFG0abcdefghijkl exposed", true},
		{"openai-style key prefix", "key sk-proj_abcdefghijklmnopqrstuv exposed", true},
		{"aws access key prefix", "key AKIAIOSFODNN7EXAMPLE exposed", true},
		{"branch name with feat", "branch: `feat/issue-42-abc123`", false},
		{"rate limit section", "### Rate Limit 待機\n- `token_limit`", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := assertNoLeak(tc.body)
			if tc.wantErr && err == nil {
				t.Errorf("expected leak error for body %q, got nil", tc.body)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("unexpected leak error for body %q: %v", tc.body, err)
			}
		})
	}
}

func TestFormatPreClaudeFailureComment_basicStructure(t *testing.T) {
	body := formatPreClaudeFailureComment("worktree", "worktree 作成に失敗しました")

	wants := []string{
		"## ⚠ Symphony 起動前失敗",
		"ステップ: `worktree`",
		"概要: `worktree 作成に失敗しました`",
		"時刻:",
	}
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("expected %q in body, got:\n%s", w, body)
		}
	}
}

func TestFormatPreClaudeFailureComment_noHintSection(t *testing.T) {
	stages := []string{"worktree", "context_fetch", "prompt_render", "proxy", "setup_log_dir", "unknown_stage"}
	for _, stage := range stages {
		body := formatPreClaudeFailureComment(stage, stageToSummary(stage))
		if strings.Contains(body, "対処の手がかり") {
			t.Errorf("stage %q: expected no hint section, got:\n%s", stage, body)
		}
		if strings.Contains(body, "~/.config/symphony") {
			t.Errorf("stage %q: expected no internal path in body, got:\n%s", stage, body)
		}
		if strings.Contains(body, "GH_CLASSIC_TOKEN") || strings.Contains(body, "SYMPHONY_GITHUB_APP_PRIVATE_KEY_PATH") {
			t.Errorf("stage %q: expected no env var name in body, got:\n%s", stage, body)
		}
	}
}

func TestFormatPreClaudeFailureComment_noAbsolutePath(t *testing.T) {
	body := formatPreClaudeFailureComment("worktree", stageToSummary("worktree"))
	if strings.Contains(body, "/home/") {
		t.Errorf("expected no absolute path in comment, got:\n%s", body)
	}
}

func TestStageToSummary_knownStages(t *testing.T) {
	cases := []struct {
		stage   string
		wantSub string
	}{
		{"worktree", "worktree 作成に失敗しました"},
		{"context_fetch", "Issue コンテキスト取得に失敗しました"},
		{"tasks_marker_missing", "Tasks コメントが未生成のため実装をスキップしました"},
		{"empty_issue_body", "Issue 本文が空"},
		{"prompt_render", "prompt のレンダリングに失敗しました"},
		{"proxy", "proxy の起動に失敗しました"},
		{"setup_log_dir", "ログディレクトリ作成に失敗しました"},
		{"classify", "prefix が認識されません"},
		{"oauth_refresh", "OAuth"},
	}
	for _, tc := range cases {
		got := stageToSummary(tc.stage)
		if !strings.Contains(got, tc.wantSub) {
			t.Errorf("stage %q: expected %q in summary, got %q", tc.stage, tc.wantSub, got)
		}
	}
}

func TestStageToSummary_unknownStage(t *testing.T) {
	got := stageToSummary("unknown_stage")
	if !strings.Contains(got, "unknown_stage") {
		t.Errorf("expected stage name in fallback summary, got %q", got)
	}
}

// rewriteTransport redirects all requests to target host (for testing).
type rewriteTransport struct {
	base   http.RoundTripper
	target string
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Host = strings.TrimPrefix(rt.target, "http://")
	clone.URL.Scheme = "http"
	return rt.base.RoundTrip(clone)
}

// mustParseTime parses "HH:MM:SS" on today's date for test fixtures.
func mustParseTime(s string) time.Time {
	now := time.Now()
	t, err := time.ParseInLocation("2006-01-02 15:04:05",
		now.Format("2006-01-02")+" "+s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}
