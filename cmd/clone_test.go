package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseRepoArg covers every shape the user types into
// `symphony clone <arg>`. PR URLs and ssh URLs are rejected to keep the
// extraHeader-based token injection from silently degrading to ambient
// auth on an SSH origin the user thinks they configured for HTTPS.
func TestParseRepoArg(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		owner     string
		repo      string
		wantError bool
	}{
		{name: "owner/repo", in: "rengotaku/symphony", owner: "rengotaku", repo: "symphony"},
		{name: "https url", in: "https://github.com/rengotaku/symphony", owner: "rengotaku", repo: "symphony"},
		{name: "https url with .git", in: "https://github.com/rengotaku/symphony.git", owner: "rengotaku", repo: "symphony"},
		{name: "owner/repo with .git", in: "rengotaku/symphony.git", owner: "rengotaku", repo: "symphony"},
		{name: "empty", in: "", wantError: true},
		{name: "single segment", in: "symphony", wantError: true},
		{name: "non-github host", in: "https://gitlab.com/o/r", wantError: true},
		{name: "ssh url rejected", in: "git@github.com:o/r.git", wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, repo, err := parseRepoArg(tc.in)
			if tc.wantError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.repo, repo)
		})
	}
}

// TestResolveCLIToken_OrderOfPrecedence pins the resolution order so a
// future refactor does not silently re-order the flag and env paths. The
// socket layer is exercised separately in internal/daemonsock; here we
// just verify the early-exit paths.
func TestResolveCLIToken_OrderOfPrecedence(t *testing.T) {
	// Point the socket path at a guaranteed-missing file so the third
	// path resolves to "" without surfacing an error.
	t.Setenv("SYMPHONY_SOCKET_PATH", "/tmp/nonexistent-symphony-socket-for-test.sock")

	t.Run("flag wins", func(t *testing.T) {
		t.Setenv("SYMPHONY_GH_TOKEN", "env-token")
		tok, err := resolveCLIToken(t.Context(), "flag-token")
		require.NoError(t, err)
		assert.Equal(t, "flag-token", tok)
	})

	t.Run("env when flag empty", func(t *testing.T) {
		t.Setenv("SYMPHONY_GH_TOKEN", "env-token")
		tok, err := resolveCLIToken(t.Context(), "")
		require.NoError(t, err)
		assert.Equal(t, "env-token", tok)
	})

	t.Run("empty when nothing set", func(t *testing.T) {
		t.Setenv("SYMPHONY_GH_TOKEN", "")
		tok, err := resolveCLIToken(t.Context(), "")
		require.NoError(t, err)
		assert.Empty(t, tok, "missing daemon must degrade to empty token, not error")
	})
}
