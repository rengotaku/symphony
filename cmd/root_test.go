package cmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runRoot(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	rootCmd.SetOut(&outBuf)
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs(args)
	logOut = &errBuf
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		logOut = nil
	})
	err = rootCmd.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func TestVersionCommand(t *testing.T) {
	t.Setenv("GH_CLASSIC_TOKEN", "test-token")
	t.Setenv("SYMPHONY_SANDBOX_PAT", "sandbox-pat")
	out, _, err := runRoot(t, "version")

	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "symphony version "), "got %q", out)
}
