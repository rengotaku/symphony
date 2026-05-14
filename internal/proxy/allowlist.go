// Package proxy manages the tinyproxy process and FQDN allow list.
package proxy

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultAllowList is the built-in FQDN allow list used when allowlist.txt is absent or empty.
var DefaultAllowList = []string{
	// GitHub
	"api.github.com",
	"github.com",
	"codeload.github.com",
	// Anthropic (claude -p API calls)
	"api.anthropic.com",
	// Go module proxy
	"proxy.golang.org",
	"sum.golang.org",
	// npm
	"registry.npmjs.org",
	// pip
	"pypi.org",
	"files.pythonhosted.org",
}

// AllowAllList returns the conceptual "allow every FQDN" list — a single
// "*" entry — for callers that want a symmetrical companion to
// LoadAllowList(). The tinyproxy config generation itself does not consume
// this slice (it branches on Options.AllowAll), but callers logging "what
// allow-list will the bot proxy use" can render this for clarity.
func AllowAllList() []string {
	return []string{"*"}
}

// AllowListPath returns the path to ~/.config/symphony/allowlist.txt.
func AllowListPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home dir: %w", err)
	}
	return filepath.Join(home, ".config", "symphony", "allowlist.txt"), nil
}

// LoadAllowList reads FQDNs from ~/.config/symphony/allowlist.txt.
// Lines starting with '#' and empty lines are ignored.
// Returns DefaultAllowList when the file is absent or yields no entries.
func LoadAllowList() ([]string, error) {
	path, err := AllowListPath()
	if err != nil {
		return nil, err
	}
	return loadAllowListFrom(path)
}

func loadAllowListFrom(path string) ([]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultAllowList, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open allowlist: %w", err)
	}
	defer func() { _ = f.Close() }()

	var hosts []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		hosts = append(hosts, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan allowlist: %w", err)
	}
	if len(hosts) == 0 {
		return DefaultAllowList, nil
	}
	return hosts, nil
}
