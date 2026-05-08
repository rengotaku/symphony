package proxy

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDenyIgnoreList contains domains that are commonly denied by the proxy
// but should not be reported in failure comments (e.g., monitoring/telemetry services).
var DefaultDenyIgnoreList = []string{
	"http-intake.logs.us5.datadoghq.com",
}

// DenyIgnoreListPath returns the path to ~/.config/symphony/denyignore.txt.
func DenyIgnoreListPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home dir: %w", err)
	}
	return filepath.Join(home, ".config", "symphony", "denyignore.txt"), nil
}

// LoadDenyIgnoreList reads FQDNs from ~/.config/symphony/denyignore.txt.
// Lines starting with '#' and empty lines are ignored.
// Returns DefaultDenyIgnoreList when the file is absent or yields no entries.
func LoadDenyIgnoreList() ([]string, error) {
	path, err := DenyIgnoreListPath()
	if err != nil {
		return nil, err
	}
	return loadDenyIgnoreListFrom(path)
}

func loadDenyIgnoreListFrom(path string) ([]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultDenyIgnoreList, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open denyignore: %w", err)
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
		return nil, fmt.Errorf("scan denyignore: %w", err)
	}
	if len(hosts) == 0 {
		return DefaultDenyIgnoreList, nil
	}
	return hosts, nil
}
