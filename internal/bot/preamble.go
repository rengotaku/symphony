package bot

import "strings"

// ModeSwitchPreamble is the boilerplate Symphony prepends to every pool
// user message so the sticky-session claude does not let prior turns
// bias the next one. #222 motivation: a phase=qa pool can host both
// Q&A and Issue Ops mode mentions; without this preamble the previous
// Q&A reasoning would leak into the next Issue Ops decision (the
// process state retains conversation history at session granularity).
//
// The text is deliberately addressed to the model in first-person
// imperative so it reads as a continuation cue, not a system instruction
// (system role is owned by the spawner's --append-system-prompt). It
// is short on purpose: longer preambles waste tokens on every turn,
// and the model already has the per-mode CLAUDE.md context loaded.
const ModeSwitchPreamble = "[Symphony] This is an independent task. Treat earlier turns in this session as background context only — base your decision and tooling choices on the new instruction below, not on prior reasoning chains."

// WithModePreamble prepends ModeSwitchPreamble to prompt with a blank
// line separator. Idempotent: a prompt that already begins with the
// preamble is returned unchanged so a callsite that wraps twice (e.g.,
// a fallback closure re-using an already-wrapped prompt) does not
// emit it twice and burn extra cache-miss tokens.
func WithModePreamble(prompt string) string {
	if strings.HasPrefix(prompt, ModeSwitchPreamble) {
		return prompt
	}
	return ModeSwitchPreamble + "\n\n" + prompt
}
