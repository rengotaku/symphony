package runner

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestClaudePermissionArgs_EmptyMode verifies that the zero value (empty
// string) produces --dangerously-skip-permissions for backwards compatibility.
func TestClaudePermissionArgs_EmptyMode(t *testing.T) {
	got := ClaudePermissionArgs("")
	assert.Equal(t, []string{"--dangerously-skip-permissions"}, got)
}

// TestClaudePermissionArgs_AutoMode verifies that "auto" produces
// --permission-mode auto.
func TestClaudePermissionArgs_AutoMode(t *testing.T) {
	got := ClaudePermissionArgs("auto")
	assert.Equal(t, []string{"--permission-mode", "auto"}, got)
}

// TestClaudePermissionArgs_UnknownMode verifies that an unrecognised mode
// falls back to --dangerously-skip-permissions (fail-safe default).
func TestClaudePermissionArgs_UnknownMode(t *testing.T) {
	got := ClaudePermissionArgs("unknown")
	assert.Equal(t, []string{"--dangerously-skip-permissions"}, got)
}
