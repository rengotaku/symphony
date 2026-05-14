package proxy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sample tinyproxy access log fragment. Mixes CONNECT lines (the canonical
// HTTPS tunnel signal), Request lines (info-level), and a NOTICE filter
// denial that ParseAllowedDomains must skip.
const sampleAllowedLog = `INFO      May 04 15:53:25.001 [149617]: Connect (file descriptor 7): client.example.com [192.0.2.1]
CONNECT   May 04 15:53:25.002 [149617]: Established connection to host "api.github.com" using file descriptor 8
INFO      May 04 15:53:25.100 [149617]: Request (file descriptor 8): CONNECT api.github.com:443 HTTP/1.1
CONNECT   May 04 15:53:26.000 [149617]: Established connection to host "example.com" using file descriptor 9
CONNECT   May 04 15:53:27.500 [149617]: Established connection to host "example.com" using file descriptor 10
NOTICE    May 04 15:53:28.958 [149617]: Proxying refused on filtered domain "denied.example.com"
INFO      May 04 15:53:29.100 [149617]: Request (file descriptor 11): GET https://registry.npmjs.org/foo HTTP/1.1
`

func TestParseAllowedDomains_ExtractsFQDNs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot-proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(sampleAllowedLog), 0o600))

	domains, err := ParseAllowedDomains(path)
	require.NoError(t, err)

	// CONNECT api.github.com (1) + Request api.github.com:443 (1) → 2
	// CONNECT example.com (2) → 2
	// Request registry.npmjs.org (1) → 1
	// NOTICE denied.example.com → 0 (filter denial must be skipped)
	want := map[string]int{
		"api.github.com":     2,
		"example.com":        2,
		"registry.npmjs.org": 1,
	}
	got := map[string]int{}
	for _, d := range domains {
		got[d.Domain] = d.Count
	}
	assert.Equal(t, want, got)

	// Filter denials must never appear in the allowed-domains output —
	// they are signal noise and #73 explicitly distinguishes the two.
	for _, d := range domains {
		assert.NotEqual(t, "denied.example.com", d.Domain)
	}
}

func TestParseAllowedDomains_SortsByCountDescThenDomainAsc(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot-proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(sampleAllowedLog), 0o600))

	domains, err := ParseAllowedDomains(path)
	require.NoError(t, err)
	require.Len(t, domains, 3)

	// Two domains tied at count=2: api.github.com sorts before example.com.
	assert.Equal(t, "api.github.com", domains[0].Domain)
	assert.Equal(t, 2, domains[0].Count)
	assert.Equal(t, "example.com", domains[1].Domain)
	assert.Equal(t, 2, domains[1].Count)
	assert.Equal(t, "registry.npmjs.org", domains[2].Domain)
	assert.Equal(t, 1, domains[2].Count)
}

func TestParseAllowedDomains_PopulatesLastSeen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot-proxy.log")
	require.NoError(t, os.WriteFile(path, []byte(sampleAllowedLog), 0o600))

	domains, err := ParseAllowedDomains(path)
	require.NoError(t, err)

	bySeen := map[string]string{}
	for _, d := range domains {
		bySeen[d.Domain] = d.LastSeen.Format("Jan _2 15:04:05")
	}
	// example.com last appeared at 15:53:27 (second CONNECT line),
	// api.github.com last appeared at 15:53:25 (Request line).
	assert.Equal(t, "May  4 15:53:27", bySeen["example.com"])
	assert.Equal(t, "May  4 15:53:25", bySeen["api.github.com"])
}

func TestParseAllowedDomains_MissingFile(t *testing.T) {
	domains, err := ParseAllowedDomains(filepath.Join(t.TempDir(), "does-not-exist.log"))
	require.NoError(t, err)
	assert.Nil(t, domains)
}

func TestParseAllowedDomains_DoesNotLeakPathOrQuery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot-proxy.log")
	// A Request line with a fake token in the query string — ParseAllowedDomains
	// must surface only the FQDN, never the path/query (#79 DoD).
	const logWithToken = `INFO      May 04 15:53:29.100 [149617]: Request (file descriptor 11): GET https://api.github.com/repos?token=secret123 HTTP/1.1
`
	require.NoError(t, os.WriteFile(path, []byte(logWithToken), 0o600))

	domains, err := ParseAllowedDomains(path)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	assert.Equal(t, "api.github.com", domains[0].Domain)
	// The struct fields hold only the FQDN/count/timestamp; no Path field
	// exists so secret123 cannot reach stdout via this path.
}
