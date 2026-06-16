package retry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestClassifyCause_ClaudeAuth401 is the DoD unit test: claude_auth_401 must
// be classified as PolicyClassAuto so the scheduler retries it automatically,
// and its cooldown must be 5 seconds (enough for the token refresh race to
// settle without burning the 200k-token cache TTL).
func TestClassifyCause_ClaudeAuth401(t *testing.T) {
	p := ClassifyCause("claude_auth_401")
	assert.Equal(t, PolicyClassAuto, p.Class,
		"claude_auth_401 must be PolicyClassAuto so the scheduler retries automatically")
	assert.Equal(t, 5, p.CooldownSecs,
		"claude_auth_401 cooldown must be 5 s — enough for token refresh race to settle")
}

// TestClassifyCause_KnownAutoSentinels guards against accidental reclassification
// of the existing auto-retry causes. Changing any of these to Mention/Infra
// would silently stop automatic retries for those failure modes.
func TestClassifyCause_KnownAutoSentinels(t *testing.T) {
	autoCauses := []string{
		"heartbeat_killed",
		"rate_limit_exceeded",
		"context_fetch",
		"claude_auth_401",
	}
	for _, cause := range autoCauses {
		t.Run(cause, func(t *testing.T) {
			p := ClassifyCause(cause)
			assert.Equal(t, PolicyClassAuto, p.Class,
				"%q must stay PolicyClassAuto", cause)
		})
	}
}

// TestClassifyCause_SelfDeclareFailedIsMention guards the #650 contrast: a
// genuine self-declare content failure (empty/error/no-checkbox LLM output)
// stays operator-actionable (Mention). Transient fetch failures must NOT use
// this cause — they are reclassified as the auto-retriable "context_fetch"
// (asserted in TestClassifyCause_KnownAutoSentinels).
func TestClassifyCause_SelfDeclareFailedIsMention(t *testing.T) {
	p := ClassifyCause("self_declare_failed")
	assert.Equal(t, PolicyClassMention, p.Class,
		"self_declare_failed must stay PolicyClassMention; network failures route to context_fetch instead")
}

// TestClassifyCause_UnknownCauseIsInfra verifies the fail-safe default:
// an unknown cause returns PolicyClassInfra so new/misspelled causes are
// never silently auto-retried.
func TestClassifyCause_UnknownCauseIsInfra(t *testing.T) {
	p := ClassifyCause("not_a_real_cause_xyz")
	assert.Equal(t, PolicyClassInfra, p.Class)
}

// TestClassifyCause_TasksMarkerMissingIsMention guards the policy decision
// that "no tasks-link marker" failures are operator-actionable (run
// `@symphony:opus tasks` first) and must NOT be auto-retried — otherwise the
// poller loops on a permanent condition and spams the issue.
func TestClassifyCause_TasksMarkerMissingIsMention(t *testing.T) {
	p := ClassifyCause("tasks_marker_missing")
	assert.Equal(t, PolicyClassMention, p.Class,
		"tasks_marker_missing must be PolicyClassMention; auto-retry would loop forever")
}

// TestClassifyCause_EmptyIssueBodyIsMention guards the #206 Phase 2 policy:
// an empty issue body means the user triggered the bot before writing the spec
// — auto-retry would loop until they edit the body, so the guidance must
// instead direct them to fill the body and set the status to Ready.
func TestClassifyCause_EmptyIssueBodyIsMention(t *testing.T) {
	p := ClassifyCause("empty_issue_body")
	assert.Equal(t, PolicyClassMention, p.Class,
		"empty_issue_body must be PolicyClassMention; auto-retry would loop until the user edits the body")
}
