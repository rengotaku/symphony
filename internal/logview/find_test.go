package logview

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestItemPrefixFromPath(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/logs/PVTI_abc-1234567890.log", "PVTI_abc"},
		{"/logs/PVTI_abc-def-1234567890.log", "PVTI_abc-def"},
		{"/logs/PVTI_lAHOADGAFs4BWfYuzgrtKm4-1777935064.log", "PVTI_lAHOADGAFs4BWfYuzgrtKm4"},
	}
	for _, c := range cases {
		got := ItemPrefixFromPath(c.path)
		if got != c.want {
			t.Errorf("ItemPrefixFromPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestParseNameWithOwner(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"git@github.com:rengotaku/dotfiles-ubuntu.git", "rengotaku/dotfiles-ubuntu"},
		{"https://github.com/rengotaku/dotfiles-ubuntu.git", "rengotaku/dotfiles-ubuntu"},
		{"https://github.com/rengotaku/dotfiles-ubuntu", "rengotaku/dotfiles-ubuntu"},
	}
	for _, c := range cases {
		got := parseNameWithOwner(c.url)
		if got != c.want {
			t.Errorf("parseNameWithOwner(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestFindNewerLog(t *testing.T) {
	dir := t.TempDir()
	prefix := "PVTI_abc"

	// Create two log files with different mtimes
	older := filepath.Join(dir, prefix+"-1000.log")
	newer := filepath.Join(dir, prefix+"-2000.log")
	for _, p := range []string{older, newer} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Ensure older has an older mtime
	past := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatal(err)
	}

	got, err := FindNewerLog(dir, prefix, older)
	if err != nil {
		t.Fatal(err)
	}
	if got != newer {
		t.Errorf("FindNewerLog returned %q, want %q", got, newer)
	}

	// Calling with the newest file should return ""
	got2, _ := FindNewerLog(dir, prefix, newer)
	if got2 != "" {
		t.Errorf("FindNewerLog with newest file should return empty, got %q", got2)
	}
}

func TestIsAllDigits(t *testing.T) {
	if !isAllDigits("1234567890") {
		t.Error("expected true for all-digit string")
	}
	if isAllDigits("123abc") {
		t.Error("expected false for mixed string")
	}
	if isAllDigits("") {
		t.Error("expected false for empty string")
	}
}
