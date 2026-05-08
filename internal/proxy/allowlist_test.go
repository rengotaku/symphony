package proxy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadAllowListFrom_absentFile(t *testing.T) {
	hosts, err := loadAllowListFrom("/nonexistent/allowlist.txt")
	require.NoError(t, err)
	assert.Equal(t, DefaultAllowList, hosts)
}

func TestLoadAllowListFrom_parsesHosts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allowlist.txt")
	content := "# comment\napi.github.com\n\ngithub.com\n  # another comment\npypi.org\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	hosts, err := loadAllowListFrom(path)
	require.NoError(t, err)
	assert.Equal(t, []string{"api.github.com", "github.com", "pypi.org"}, hosts)
}

func TestLoadAllowListFrom_emptyFileFallsBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allowlist.txt")
	content := "# only comments\n\n   \n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	hosts, err := loadAllowListFrom(path)
	require.NoError(t, err)
	assert.Equal(t, DefaultAllowList, hosts)
}

func TestDefaultAllowList_notEmpty(t *testing.T) {
	assert.NotEmpty(t, DefaultAllowList)
	for _, h := range DefaultAllowList {
		assert.NotEmpty(t, h)
	}
}
