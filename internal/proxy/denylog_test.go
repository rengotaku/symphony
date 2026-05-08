package proxy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDeniedDomains_extractsAndCounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(`CONNECT     May 04 15:43:01.000 [149617]: Connect "api.github.com:443"
NOTICE    May 04 15:53:28.958 [149617]: Proxying refused on filtered domain "platform.claude.com"
NOTICE    May 04 15:53:30.123 [149617]: Proxying refused on filtered domain "platform.claude.com"
NOTICE    May 04 15:53:41.218 [149617]: Proxying refused on filtered domain "http-intake.logs.us5.datadoghq.com"
INFO    May 04 15:53:42.000 [149617]: noise
NOTICE    May 04 15:53:50.000 [149617]: Proxying refused on filtered domain "platform.claude.com"
`), 0o600))

	got, err := ParseDeniedDomains(path, nil)
	require.NoError(t, err)

	// platform.claude.com (3) should be ranked first; same-count entries sort by domain ascending.
	require.Len(t, got, 2)
	assert.Equal(t, DeniedDomain{Domain: "platform.claude.com", Count: 3}, got[0])
	assert.Equal(t, DeniedDomain{Domain: "http-intake.logs.us5.datadoghq.com", Count: 1}, got[1])
}

func TestParseDeniedDomains_ignoreFiltersOut(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(`NOTICE    May 04 15:53:28.958 [149617]: Proxying refused on filtered domain "platform.claude.com"
NOTICE    May 04 15:53:41.218 [149617]: Proxying refused on filtered domain "http-intake.logs.us5.datadoghq.com"
NOTICE    May 04 15:53:50.000 [149617]: Proxying refused on filtered domain "platform.claude.com"
`), 0o600))

	ignore := []string{"http-intake.logs.us5.datadoghq.com"}
	got, err := ParseDeniedDomains(path, ignore)
	require.NoError(t, err)

	require.Len(t, got, 1)
	assert.Equal(t, DeniedDomain{Domain: "platform.claude.com", Count: 2}, got[0])
}

func TestParseDeniedDomains_ignoreAllYieldsNil(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(`NOTICE - Proxying refused on filtered domain "noise.example.com"
`), 0o600))

	got, err := ParseDeniedDomains(path, []string{"noise.example.com"})
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestParseDeniedDomains_missingFile(t *testing.T) {
	got, err := ParseDeniedDomains(filepath.Join(t.TempDir(), "nonexistent.log"), nil)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestParseDeniedDomains_noDenyLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(`CONNECT line\nINFO line\n`), 0o600))

	got, err := ParseDeniedDomains(path, nil)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestParseDeniedDomains_sortsByCountThenName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(`NOTICE - Proxying refused on filtered domain "b.example.com"
NOTICE - Proxying refused on filtered domain "a.example.com"
NOTICE - Proxying refused on filtered domain "c.example.com"
NOTICE - Proxying refused on filtered domain "a.example.com"
`), 0o600))

	got, err := ParseDeniedDomains(path, nil)
	require.NoError(t, err)
	require.Len(t, got, 3)

	assert.Equal(t, "a.example.com", got[0].Domain)
	assert.Equal(t, 2, got[0].Count)
	// Tied at 1 — alphabetical.
	assert.Equal(t, "b.example.com", got[1].Domain)
	assert.Equal(t, "c.example.com", got[2].Domain)
}
