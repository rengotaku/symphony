package cmd

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveRepoMainDir covers both ways `symphony tree list` can find
// its target: explicit --repo, and cwd-inference when the user runs the
// command from inside an existing worktree.
func TestResolveRepoMainDir(t *testing.T) {
	t.Run("explicit repo wins", func(t *testing.T) {
		workspace := filepath.Join(t.TempDir(), "workspace")
		got, err := resolveRepoMainDir(workspace, "symphony")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(workspace, "symphony", "main"), got)
	})

	t.Run("rejects cwd outside workspace", func(t *testing.T) {
		// resolveRepoMainDir reads os.Getwd; if cwd is not under
		// workspaceDir we should get a clear error rather than a path
		// that does not exist on disk.
		_, err := resolveRepoMainDir("/definitely-not-a-prefix-of-cwd", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside workspace dir")
	})
}

// TestConfirmRemove covers the inline confirmation prompt — both the
// happy path (user types y) and the safe-default path (user types
// anything else / declines).
func TestConfirmRemove(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "y", input: "y\n", want: true},
		{name: "yes", input: "yes\n", want: true},
		{name: "Y caps", input: "Y\n", want: true},
		{name: "n", input: "n\n", want: false},
		{name: "empty", input: "\n", want: false},
		{name: "random", input: "maybe\n", want: false},
		{name: "eof", input: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			ok, err := confirmRemove(strings.NewReader(tc.input), &out, "/tmp/x")
			require.NoError(t, err)
			assert.Equal(t, tc.want, ok)
			assert.Contains(t, out.String(), "/tmp/x")
		})
	}
}
