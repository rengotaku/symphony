package proxy

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFilter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxy.filter")

	hosts := []string{"api.github.com", "pypi.org", "files.pythonhosted.org"}
	require.NoError(t, writeFilter(path, hosts))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	assert.Equal(t, []string{
		`^api\.github\.com`,
		`^pypi\.org`,
		`^files\.pythonhosted\.org`,
	}, lines)
}

func TestWriteFilter_dotsEscaped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxy.filter")

	require.NoError(t, writeFilter(path, []string{"example.com"}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `^example\.com`)
	assert.NotContains(t, string(data), "^example.com\n")
}

func TestWriteConf(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxy.conf")
	data := confData{
		Port:       "19000",
		LogFile:    "/tmp/proxy.log",
		FilterFile: "/tmp/proxy.filter",
	}

	require.NoError(t, writeConf(path, data))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	s := string(content)
	assert.Contains(t, s, "Port 19000")
	assert.Contains(t, s, "Listen 127.0.0.1")
	assert.Contains(t, s, `LogFile "/tmp/proxy.log"`)
	assert.Contains(t, s, `Filter "/tmp/proxy.filter"`)
	assert.Contains(t, s, "FilterType ere")
	assert.Contains(t, s, "FilterDefaultDeny Yes")
	assert.Contains(t, s, "ConnectPort 443")
}

func TestWriteConf_AllowAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxy.conf")
	data := confData{
		Port:       "19001",
		LogFile:    "/tmp/allow-all-proxy.log",
		FilterFile: "/tmp/should-be-ignored.filter",
		AllowAll:   true,
	}

	require.NoError(t, writeConf(path, data))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	s := string(content)
	assert.Contains(t, s, "Port 19001")
	assert.Contains(t, s, `LogFile "/tmp/allow-all-proxy.log"`)
	assert.Contains(t, s, "FilterDefaultDeny No")
	// The Filter / FilterType directives must be omitted in AllowAll mode so
	// tinyproxy forwards every CONNECT and the log captures the FQDNs for
	// later allow-list mining (#79).
	assert.NotContains(t, s, "Filter ")
	assert.NotContains(t, s, "FilterType")
	assert.NotContains(t, s, "FilterDefaultDeny Yes")
	assert.Contains(t, s, "ConnectPort 443")
}

func TestNew_AllowAllFlagPropagates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	logPath := filepath.Join(t.TempDir(), "bot-thread-1-proxy.log")

	m, err := New(Options{LogPath: logPath, AllowAll: true})
	require.NoError(t, err)
	assert.True(t, m.allowAll)
}

func TestAllowAllList_ReturnsWildcard(t *testing.T) {
	list := AllowAllList()
	assert.Equal(t, []string{"*"}, list)
}

func TestCheckPortFree_freePort(t *testing.T) {
	// Find a free port by binding, then release and verify checkPortFree passes.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	require.NoError(t, l.Close())

	require.NoError(t, checkPortFree("127.0.0.1", port))
}

func TestCheckPortFree_inUse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)

	err = checkPortFree("127.0.0.1", port)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already in use")
}

func TestEnvVars(t *testing.T) {
	m := &Manager{port: "19000"}

	vars := m.EnvVars()
	expected := "http://127.0.0.1:19000"
	assert.Contains(t, vars, "HTTP_PROXY="+expected)
	assert.Contains(t, vars, "HTTPS_PROXY="+expected)
	assert.Contains(t, vars, "NO_PROXY=localhost,127.0.0.1")
}

func TestNew_perItemPaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	logPath := filepath.Join(t.TempDir(), "PVTI_abc-1730000000-proxy.log")
	m, err := New(Options{LogPath: logPath})
	require.NoError(t, err)

	assert.Equal(t, logPath, m.LogPath())
	// Conf and filter files should be derived from the log basename so two
	// concurrent Managers don't clobber each other.
	assert.Contains(t, m.confFile, "PVTI_abc-1730000000")
	assert.Contains(t, m.filterFile, "PVTI_abc-1730000000")
}

func TestNew_defaultLogPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	m, err := New(Options{})
	require.NoError(t, err)

	assert.Equal(t, filepath.Join(home, ".config", "symphony", "logs", "proxy.log"), m.LogPath())
	assert.Contains(t, m.confFile, "tinyproxy.conf")
	assert.Contains(t, m.filterFile, "tinyproxy.filter")
}

func TestStemForLog(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"/x/y/PVTI_abc-1730-proxy.log", "PVTI_abc-1730"},
		{"/x/y/proxy.log", "tinyproxy"},
		{"proxy.log", "tinyproxy"},
		{"/x/foo.log", "foo"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, stemForLog(tt.in), "stemForLog(%q)", tt.in)
	}
}

func TestNew_perItemInstancesDoNotShareFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	logA := filepath.Join(t.TempDir(), "PVTI_A-1-proxy.log")
	logB := filepath.Join(t.TempDir(), "PVTI_B-2-proxy.log")

	a, err := New(Options{LogPath: logA})
	require.NoError(t, err)
	b, err := New(Options{LogPath: logB})
	require.NoError(t, err)

	// Two concurrent per-item Managers must derive distinct conf/filter/log
	// paths so they don't clobber each other when both are running.
	assert.NotEqual(t, a.LogPath(), b.LogPath())
	assert.NotEqual(t, a.confFile, b.confFile)
	assert.NotEqual(t, a.filterFile, b.filterFile)
}

func TestAllocatePort(t *testing.T) {
	// Allocate two ports; they should be valid and (almost certainly) different.
	p1, err := allocatePort()
	require.NoError(t, err)
	p2, err := allocatePort()
	require.NoError(t, err)

	n1, err := strconv.Atoi(p1)
	require.NoError(t, err)
	require.Greater(t, n1, 0)
	require.Less(t, n1, 65536)

	// Verify we can actually bind to the allocated port (i.e., it's free).
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", p2))
	require.NoError(t, err)
	_ = l.Close()
}
