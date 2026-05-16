package runner

import (
	"strings"
	"testing"
	"time"
)

// TestFormatRetryGuidance_allCauses verifies that each known cause produces
// the expected guidance text.
func TestFormatRetryGuidance_allCauses(t *testing.T) {
	cases := []struct {
		cause       string
		wantContain string
		wantAbsent  string
	}{
		// auto class
		{
			cause:       "heartbeat_killed",
			wantContain: "自動で再走されます",
		},
		{
			cause:       "context_fetch",
			wantContain: "自動で再走されます",
		},
		// mention class
		{
			cause:       "no_pr_created",
			wantContain: "Claude が PR を作成せずに完了しました",
		},
		{
			cause:       "no_pr_created",
			wantContain: MentionRetry,
		},
		{
			cause:       "timeout",
			wantContain: "タイムアウトで停止しました",
		},
		{
			cause:       "timeout",
			wantContain: MentionRetry,
		},
		{
			cause:       "worktree",
			wantContain: "worktree セットアップ失敗",
		},
		{
			cause:       "worktree",
			wantContain: MentionRetry,
		},
		{
			cause:       "worktree_ensure_clone",
			wantContain: "worktree セットアップ失敗",
		},
		// infra class
		{
			cause:       "runtime_error",
			wantContain: "人手介入推奨",
		},
		{
			cause:       "runtime_error",
			wantContain: MentionRetryForce,
		},
		{
			cause:       "prompt_render",
			wantContain: "実装バグの可能性",
		},
		{
			cause:       "oauth_refresh",
			wantContain: "OAuth token refresh 失敗",
		},
		{
			cause:       "install_token",
			wantContain: "install token 取得失敗",
		},
		{
			cause:       "proxy",
			wantContain: "proxy 起動失敗",
		},
		{
			cause:       "setup_log_dir",
			wantContain: "ログディレクトリ作成失敗",
		},
	}
	for _, tc := range cases {
		t.Run(tc.cause+"/"+tc.wantContain, func(t *testing.T) {
			got := formatRetryGuidance(tc.cause, 1, 2, 0)
			if !strings.Contains(got, tc.wantContain) {
				t.Errorf("cause %q: expected %q in guidance, got:\n%s", tc.cause, tc.wantContain, got)
			}
			if tc.wantAbsent != "" && strings.Contains(got, tc.wantAbsent) {
				t.Errorf("cause %q: expected %q absent in guidance, got:\n%s", tc.cause, tc.wantAbsent, got)
			}
		})
	}
}

// TestFormatRetryGuidance_emptyCauseFallback verifies that an empty cause returns
// "" (fallback — existing comment body is kept unchanged).
func TestFormatRetryGuidance_emptyCauseFallback(t *testing.T) {
	got := formatRetryGuidance("", 1, 2, 0)
	if got != "" {
		t.Errorf("expected empty string for empty cause, got %q", got)
	}
}

// TestFormatRetryGuidance_unknownCauseInfraFallback verifies that an unrecognised
// cause uses the infra fallback guidance (safe default).
func TestFormatRetryGuidance_unknownCauseInfraFallback(t *testing.T) {
	got := formatRetryGuidance("totally_unknown_cause", 1, 2, 0)
	if got == "" {
		t.Error("expected non-empty guidance for unknown cause, got empty string")
	}
	if !strings.Contains(got, MentionRetryForce) {
		t.Errorf("expected %q in unknown-cause guidance (infra fallback), got:\n%s", MentionRetryForce, got)
	}
}

// TestFormatRetryGuidance_rateLimitUTCFormat verifies that the rate limit reset
// time is formatted in RFC3339 UTC (not local TZ).
func TestFormatRetryGuidance_rateLimitUTCFormat(t *testing.T) {
	resetAt := time.Date(2026, 5, 16, 12, 34, 56, 0, time.UTC).Unix()
	got := formatRetryGuidance("rate_limit_exceeded", 1, 2, resetAt)
	if !strings.Contains(got, "2026-05-16T12:34:56Z") {
		t.Errorf("expected RFC3339 UTC reset time in guidance, got:\n%s", got)
	}
}

// TestFormatRetryGuidance_rateLimitZeroResetAt verifies that a zero reset time
// shows "不明" instead of a Unix-epoch timestamp.
func TestFormatRetryGuidance_rateLimitZeroResetAt(t *testing.T) {
	got := formatRetryGuidance("rate_limit_exceeded", 1, 2, 0)
	if !strings.Contains(got, "不明") {
		t.Errorf("expected '不明' for zero rateLimitResetAt, got:\n%s", got)
	}
}

// TestFormatRetryGuidance_atCapAddsCapNote verifies that when attempt == maxAttempts
// the auto-class guidance appends the cap-reached note with MentionRetry.
func TestFormatRetryGuidance_atCapAddsCapNote(t *testing.T) {
	got := formatRetryGuidance("heartbeat_killed", 2, 2, 0) // attempt==maxAttempts
	if !strings.Contains(got, "試行上限に到達済み") {
		t.Errorf("expected cap-reached note, got:\n%s", got)
	}
	if !strings.Contains(got, MentionRetry) {
		t.Errorf("expected %q in cap-reached note, got:\n%s", MentionRetry, got)
	}
}

// TestFormatRetryGuidance_belowCapNoCapNote verifies that when below the cap
// the auto-class guidance does NOT include the cap note.
func TestFormatRetryGuidance_belowCapNoCapNote(t *testing.T) {
	got := formatRetryGuidance("heartbeat_killed", 1, 2, 0)
	if strings.Contains(got, "試行上限に到達済み") {
		t.Errorf("expected no cap-reached note when below cap, got:\n%s", got)
	}
}

// TestFormatSuccessComment_attempt1NoSuffix verifies that attempt=1 produces
// no attempt suffix (noise reduction for first runs).
func TestFormatSuccessComment_attempt1NoSuffix(t *testing.T) {
	got := formatSuccessComment("https://github.com/owner/repo/pull/42", 1, 2)
	if strings.Contains(got, "attempt") {
		t.Errorf("expected no 'attempt' suffix for attempt=1, got %q", got)
	}
	if !strings.Contains(got, "✅") {
		t.Errorf("expected ✅ in success comment, got %q", got)
	}
	if !strings.Contains(got, "https://github.com/owner/repo/pull/42") {
		t.Errorf("expected PR URL in success comment, got %q", got)
	}
}

// TestFormatSuccessComment_attempt2ShowsSuffix verifies that attempt=2 shows
// the N/M suffix.
func TestFormatSuccessComment_attempt2ShowsSuffix(t *testing.T) {
	got := formatSuccessComment("https://github.com/owner/repo/pull/42", 2, 2)
	if !strings.Contains(got, "attempt 2/2") {
		t.Errorf("expected 'attempt 2/2' in success comment, got %q", got)
	}
}

// TestFormatSuccessComment_zeroMaxAttemptsNoSlash verifies that when maxAttempts
// is 0 (unconfigured), the suffix shows just "attempt N" without "/M".
func TestFormatSuccessComment_zeroMaxAttemptsNoSlash(t *testing.T) {
	got := formatSuccessComment("https://github.com/owner/repo/pull/42", 2, 0)
	if !strings.Contains(got, "attempt 2") {
		t.Errorf("expected 'attempt 2' in success comment, got %q", got)
	}
	if strings.Contains(got, "attempt 2/") {
		t.Errorf("expected no '/' when maxAttempts=0, got %q", got)
	}
}

// TestFormatFailureComment_attemptSuffixAbsentForFirstRun verifies that attempt=1
// does not add an Attempt line to the comment body.
func TestFormatFailureComment_attemptSuffixAbsentForFirstRun(t *testing.T) {
	body := formatFailureComment(1, killCauseTimeout, nil, 0, 1, 2, 0)
	if strings.Contains(body, "Attempt:") {
		t.Errorf("expected no Attempt line for first run, got:\n%s", body)
	}
}

// TestFormatFailureComment_attemptSuffixPresentForRetry verifies that attempt=2
// adds the N/M attempt line.
func TestFormatFailureComment_attemptSuffixPresentForRetry(t *testing.T) {
	body := formatFailureComment(1, killCauseTimeout, nil, 0, 2, 2, 0)
	if !strings.Contains(body, "Attempt: `2/2`") {
		t.Errorf("expected 'Attempt: `2/2`' for retry run, got:\n%s", body)
	}
}

// TestFormatFailureComment_guidanceAppearsForKnownCause verifies that guidance
// is appended to the comment when the cause is known.
func TestFormatFailureComment_guidanceAppearsForKnownCause(t *testing.T) {
	body := formatFailureComment(1, killCauseNoPR, nil, 0, 1, 2, 0)
	if !strings.Contains(body, MentionRetry) {
		t.Errorf("expected guidance with MentionRetry for no_pr_created, got:\n%s", body)
	}
}

// TestFormatFailureComment_guidanceAbsentForEmptyCause verifies that an empty
// cause produces no guidance section (regression safety net).
func TestFormatFailureComment_guidanceAbsentForEmptyCause(t *testing.T) {
	body := formatFailureComment(1, "", nil, 0, 1, 2, 0)
	if strings.Contains(body, "---") {
		t.Errorf("expected no guidance separator for empty cause, got:\n%s", body)
	}
}

// TestFormatFailureComment_runtimeErrorGuidance verifies "人手介入推奨" and
// retry:force are present in the runtime_error comment.
func TestFormatFailureComment_runtimeErrorGuidance(t *testing.T) {
	body := formatFailureComment(1, killCauseRuntime, nil, 0, 1, 2, 0)
	if !strings.Contains(body, "人手介入推奨") {
		t.Errorf("expected '人手介入推奨' in runtime_error comment, got:\n%s", body)
	}
	if !strings.Contains(body, MentionRetryForce) {
		t.Errorf("expected %q in runtime_error comment, got:\n%s", MentionRetryForce, body)
	}
}

// TestMentionRetryConst confirms the canonical mention command value.
// If sub B (#119) changes the syntax, this test acts as a change detector.
func TestMentionRetryConst(t *testing.T) {
	if MentionRetry != "@symphony:opus retry" {
		t.Errorf("MentionRetry = %q, want %q", MentionRetry, "@symphony:opus retry")
	}
	if MentionRetryForce != "@symphony:opus retry:force" {
		t.Errorf("MentionRetryForce = %q, want %q", MentionRetryForce, "@symphony:opus retry:force")
	}
}
