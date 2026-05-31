package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// --- helpers ---

type fakePRBodyRepairStore struct {
	attempts map[string]int
}

func newFakePRBodyRepairStore() *fakePRBodyRepairStore {
	return &fakePRBodyRepairStore{attempts: make(map[string]int)}
}

func (f *fakePRBodyRepairStore) prKey(repoWithOwner string, prNumber int) string {
	var buf strings.Builder
	buf.WriteString(repoWithOwner)
	buf.WriteByte('#')
	n := prNumber
	if n == 0 {
		buf.WriteByte('0')
	} else {
		digits := make([]byte, 0, 10)
		for n > 0 {
			digits = append(digits, byte('0'+n%10))
			n /= 10
		}
		for i := len(digits) - 1; i >= 0; i-- {
			buf.WriteByte(digits[i])
		}
	}
	return buf.String()
}

func (f *fakePRBodyRepairStore) GetPRBodyRepairAttempts(_ context.Context, repoWithOwner string, prNumber int) (int, error) {
	return f.attempts[f.prKey(repoWithOwner, prNumber)], nil
}

func (f *fakePRBodyRepairStore) IncrementPRBodyRepairAttempts(_ context.Context, repoWithOwner string, prNumber int) (int, error) {
	k := f.prKey(repoWithOwner, prNumber)
	f.attempts[k]++
	return f.attempts[k], nil
}

// newPRBodyTestServer builds a test HTTP server that returns a fixed PR response.
func newPRBodyTestServer(state string, draft bool, body string) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/owner/repo/pulls/1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 1,
			"state":  state,
			"draft":  draft,
			"body":   body,
		})
	})
	return httptest.NewServer(mux)
}

// newPRBodyTestChecker constructs a PRBodyChecker wired to a test HTTP server.
func newPRBodyTestChecker(t *testing.T, srv *httptest.Server, prs map[string][]int, store *fakePRBodyRepairStore) *PRBodyChecker {
	t.Helper()
	cfg := &config.Config{}
	cfg.Set("gh_classic_token", "test-token")
	lister := &staticIssuePRLister{prs: prs}
	c := NewPRBodyChecker(cfg, lister, store, "/workspace")
	c.hc = &http.Client{Transport: &rewriteBaseTransport{base: srv.URL}}
	// Stub runClaude and applyPRBody so tests don't need real binaries.
	c.runClaude = func(_ context.Context, _ string, _ string) (string, error) {
		return prBodyCheckerGoodBody(), nil
	}
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		return nil
	}
	return c
}

// prBodyCheckerGoodBody returns a PR body that passes all validation checks.
func prBodyCheckerGoodBody() string {
	return `## 概要

このPRはテスト用の実装です。変更内容の説明がここに入ります。十分な長さの概要を書きます。

## 関連 Issue

Refs: #511
Closes: #520

## Affects

なし

## 変更タイプ

- [x] feat: 新機能
- [ ] fix: バグ修正

## 動作確認手順（ローカル起動）

` + "```bash" + `
make build
./symphony daemon
` + "```" + `

### 動作確認シナリオ

- [x] daemon が起動すること

## テスト

- [x] ` + "`make ci` PASS" + `
- [x] 新規/変更コードに対するユニットテストを追加した

## チェックリスト

- [x] ` + "`Refs:`" + ` / ` + "`Closes:`" + ` の使い分けが正しい
- [x] 機密情報を含まない
`
}

// --- validatePRBody tests ---

func TestValidatePRBody_SufficientBody(t *testing.T) {
	insufficient, reasons := validatePRBody(prBodyCheckerGoodBody())
	assert.False(t, insufficient, "good body must pass; reasons: %v", reasons)
	assert.Empty(t, reasons)
}

func TestValidatePRBody_TooShort(t *testing.T) {
	insufficient, reasons := validatePRBody("short")
	assert.True(t, insufficient)
	found := false
	for _, r := range reasons {
		if strings.Contains(r, "短すぎます") {
			found = true
		}
	}
	assert.True(t, found, "expected 'too short' reason; got %v", reasons)
}

func TestValidatePRBody_MissingRequiredSection(t *testing.T) {
	// Body long enough but missing "## テスト"
	body := strings.Repeat("x", 50) + "\n## 概要\n\ntest test test\n## 関連 Issue\n\n## 動作確認手順\n\n- [x] done\n"
	insufficient, reasons := validatePRBody(body)
	assert.True(t, insufficient)
	found := false
	for _, r := range reasons {
		if strings.Contains(r, "## テスト") {
			found = true
		}
	}
	assert.True(t, found, "expected missing-section reason; got %v", reasons)
}

func TestValidatePRBody_AllCheckboxesUnchecked(t *testing.T) {
	body := prBodyCheckerGoodBody()
	// Replace all [x] with [ ]
	body = strings.ReplaceAll(body, "[x]", "[ ]")
	insufficient, reasons := validatePRBody(body)
	assert.True(t, insufficient)
	found := false
	for _, r := range reasons {
		if strings.Contains(r, "全て未チェック") {
			found = true
		}
	}
	assert.True(t, found, "expected all-unchecked reason; got %v", reasons)
}

// --- countCheckboxes tests ---

func TestCountCheckboxes_Mixed(t *testing.T) {
	body := "- [ ] one\n- [x] two\n- [X] three\n* [ ] four\n* [x] five\n"
	total, checked := countCheckboxes(body)
	assert.Equal(t, 5, total)
	assert.Equal(t, 3, checked)
}

func TestCountCheckboxes_AllUnchecked(t *testing.T) {
	body := "- [ ] one\n- [ ] two\n"
	total, checked := countCheckboxes(body)
	assert.Equal(t, 2, total)
	assert.Equal(t, 0, checked)
}

func TestCountCheckboxes_Empty(t *testing.T) {
	total, checked := countCheckboxes("")
	assert.Equal(t, 0, total)
	assert.Equal(t, 0, checked)
}

// --- PRBodyChecker.Dispatch tests ---

func TestPRBodyChecker_SkipsNonInReviewItems(t *testing.T) {
	srv := newPRBodyTestServer("open", false, "short")
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: "backlog-option-id", // not In Review
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "non-InReview item must not trigger repair")
}

func TestPRBodyChecker_SkipsWhenNoPRLinked(t *testing.T) {
	srv := newPRBodyTestServer("open", false, "short")
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{}, store) // no PRs

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "no linked PR must not trigger repair")
}

func TestPRBodyChecker_SkipsWhenPRClosed(t *testing.T) {
	srv := newPRBodyTestServer("closed", false, "short")
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "closed PR must not trigger repair")
}

func TestPRBodyChecker_SkipsWhenDraftPR(t *testing.T) {
	srv := newPRBodyTestServer("open", true /* draft */, "short")
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "draft PR must not trigger repair")
}

func TestPRBodyChecker_SkipsWhenBodySufficient(t *testing.T) {
	srv := newPRBodyTestServer("open", false, prBodyCheckerGoodBody())
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "sufficient PR body must not trigger repair")
}

func TestPRBodyChecker_MaxAttemptsGuard(t *testing.T) {
	srv := newPRBodyTestServer("open", false, "short") // insufficient body
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	// Pre-fill the store to simulate maxAttempts already reached.
	for i := 0; i < defaultMaxRepairAttempts; i++ {
		_, _ = store.IncrementPRBodyRepairAttempts(context.Background(), "owner/repo", 1)
	}

	applied := false
	c.applyPRBody = func(_ context.Context, _ string, _ int, _ string) error {
		applied = true
		return nil
	}

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.False(t, applied, "max-attempts-reached must not trigger another repair")
}

func TestPRBodyChecker_AttemptsIncrementOnRepair(t *testing.T) {
	srv := newPRBodyTestServer("open", false, "short") // insufficient body
	defer srv.Close()

	store := newFakePRBodyRepairStore()
	thread := ThreadKey{NameWithOwner: "owner/repo", Number: 42}
	c := newPRBodyTestChecker(t, srv, map[string][]int{thread.String(): {1}}, store)

	repairCalled := false
	c.runClaude = func(_ context.Context, _ string, _ string) (string, error) {
		repairCalled = true
		return prBodyCheckerGoodBody(), nil
	}

	// Build a fake worktree directory matching the glob pattern.
	fakeWorkspace := t.TempDir()
	repoDir := fakeWorkspace + "/repo"
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	worktreeDir := repoDir + "/repo--feat-issue-42-abc"
	require.NoError(t, os.MkdirAll(worktreeDir+"/.git", 0o755))
	c.workspaceDir = fakeWorkspace

	item := Item{
		StatusOptionID: config.StatusInReview,
		Thread:         thread,
	}
	err := c.Dispatch(context.Background(), item)
	require.NoError(t, err)
	assert.True(t, repairCalled, "runClaude must be called when body is insufficient and worktree exists")

	// Attempt count must be incremented.
	n, _ := store.GetPRBodyRepairAttempts(context.Background(), "owner/repo", 1)
	assert.Equal(t, 1, n, "attempt counter must be 1 after one successful repair")
}
