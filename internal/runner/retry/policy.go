// Package retry implements cause-based retry policy and scheduling for the runner.
package retry

// PolicyClass is the retry tier for a failure cause.
type PolicyClass string

const (
	// PolicyClassAuto causes are retried automatically by the scheduler.
	PolicyClassAuto PolicyClass = "auto"
	// PolicyClassMention causes require explicit user mention to retry.
	PolicyClassMention PolicyClass = "mention"
	// PolicyClassInfra causes indicate infrastructure failures; silent skip only.
	PolicyClassInfra PolicyClass = "infra"
)

// Policy describes how the scheduler handles a specific failure cause.
type Policy struct {
	Cause        string
	Class        PolicyClass
	CooldownSecs int // fixed cooldown when ResetsAt is unavailable
}

// defaultPolicy is returned for any cause not in causeTable (fail-safe = infra).
var defaultPolicy = Policy{Class: PolicyClassInfra}

// causeTable maps known failure causes to their retry policy.
// Order is not significant; ClassifyCause does a linear scan.
var causeTable = []Policy{
	{Cause: "heartbeat_killed", Class: PolicyClassAuto, CooldownSecs: 45},
	{Cause: "rate_limit_exceeded", Class: PolicyClassAuto, CooldownSecs: 60},
	{Cause: "context_fetch", Class: PolicyClassAuto, CooldownSecs: 45},
	{Cause: "claude_auth_401", Class: PolicyClassAuto, CooldownSecs: 5},
	{Cause: "timeout", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "no_pr_created", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "worktree", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "worktree_ensure_clone", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "tasks_marker_missing", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "empty_issue_body", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "self_declare_failed", Class: PolicyClassMention, CooldownSecs: 0},
	{Cause: "runtime_error", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "prompt_render", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "oauth_refresh", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "install_token", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "proxy", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "setup_log_dir", Class: PolicyClassInfra, CooldownSecs: 0},
	{Cause: "sandbox_pat_scope_insufficient", Class: PolicyClassInfra, CooldownSecs: 0},
}

// ClassifyCause returns the Policy for the given cause string.
// Unknown causes return PolicyClassInfra as the fail-safe default.
func ClassifyCause(cause string) Policy {
	for _, p := range causeTable {
		if p.Cause == cause {
			return p
		}
	}
	p := defaultPolicy
	p.Cause = cause
	return p
}
