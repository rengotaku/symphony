package runner

// ClaudePermissionArgs returns the claude CLI flag(s) for the given
// permission mode.
//   - "" (empty, default) → ["--dangerously-skip-permissions"]
//   - "auto"              → ["--permission-mode", "auto"]
//
// The two flags are mutually exclusive in the claude CLI, so the result is
// always one of these two shapes — never both.
func ClaudePermissionArgs(mode string) []string {
	if mode == "auto" {
		return []string{"--permission-mode", "auto"}
	}
	return []string{"--dangerously-skip-permissions"}
}
