package detectionevent

// Skip reason constants for detection_events.skip_reason (#517).
// Aggregated here so neither Go call sites nor the frontend need to
// scatter magic string literals — use these constants everywhere.
const (
	// SkipReasonNoMention: comment detected but contained no @bot mention.
	SkipReasonNoMention = "no_mention"

	// SkipReasonAuthorNotAllowed: comment author is not in the allowed-users list.
	SkipReasonAuthorNotAllowed = "author_not_allowed"

	// SkipReasonScopeMissing: Issue has no bot_project_items row yet.
	SkipReasonScopeMissing = "scope_missing"

	// SkipReasonExternalPRParentUnknown: PR comment's parent Issue could not be resolved.
	SkipReasonExternalPRParentUnknown = "external_pr_parent_unknown"

	// SkipReasonScopeMissingPR: PR's parent Issue is outside the configured scope.
	SkipReasonScopeMissingPR = "scope_missing_pr"

	// SkipReasonShutdown: event dropped during graceful daemon shutdown.
	SkipReasonShutdown = "shutdown"

	// SkipReasonNotRocketReaction: reaction emoji was not 🚀.
	SkipReasonNotRocketReaction = "not_rocket_reaction"

	// SkipReasonReactorNotAllowed: 🚀 reactor is not in the allowed-users list.
	SkipReasonReactorNotAllowed = "reactor_not_allowed"

	// SkipReasonDuplicateRocket: 🚀 reaction for this issue already processed.
	SkipReasonDuplicateRocket = "duplicate_rocket"

	// SkipReasonThrottleSkipped: checkGuards returned gateOK=false due to
	// ThrottleSkipTurnCap — the per-window turn cap was reached (#517).
	SkipReasonThrottleSkipped = "throttle_skipped"

	// SkipReasonSessionLimitOnly: Claude runner (direct or pool) hit the
	// session/context-window limit. The turn produced no usable output
	// and is not charged to the per-window quota (#517).
	SkipReasonSessionLimitOnly = "session_limit_only"
)
