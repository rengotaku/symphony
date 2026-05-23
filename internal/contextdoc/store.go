package contextdoc

import (
	"fmt"
	"os"
	"path/filepath"
)

// EnsureDir creates the context directory for the given top-level parent,
// returning its absolute host path. The directory is created with 0o700 so
// only the symphony user can read it.
func EnsureDir(home, owner, repo string, topLevelParent int) (string, error) {
	dir := Dir(home, owner, repo, topLevelParent)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("contextdoc: mkdir %s: %w", dir, err)
	}
	return dir, nil
}

// IndexExists returns true when the `_index.md` file for the given top-level
// parent is present on disk. Used by callers to decide whether the initial
// GitHub-API-driven generation is still needed.
func IndexExists(home, owner, repo string, topLevelParent int) bool {
	_, err := os.Stat(IndexPath(home, owner, repo, topLevelParent))
	return err == nil
}

// WriteIndex writes the parent issue summary markdown. Creates the directory
// if it does not already exist. Atomic via a temp file + rename so concurrent
// readers (e.g. a sandbox ro-bind) never observe a half-written file.
func WriteIndex(home, owner, repo string, topLevelParent int, content []byte) error {
	if _, err := EnsureDir(home, owner, repo, topLevelParent); err != nil {
		return err
	}
	return writeAtomic(IndexPath(home, owner, repo, topLevelParent), content)
}

// WriteSubIssue writes the markdown file for a single sub-issue inside the
// top-level parent's context directory. Atomic via temp-file + rename.
func WriteSubIssue(home, owner, repo string, topLevelParent, subIssue int, content []byte) error {
	if _, err := EnsureDir(home, owner, repo, topLevelParent); err != nil {
		return err
	}
	return writeAtomic(SubIssuePath(home, owner, repo, topLevelParent, subIssue), content)
}

// writeAtomic writes data to path via a temp file in the same directory then
// renames it into place. The 0o600 perm matches the surrounding 0o700 dir so
// the files are visible only to the symphony user.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ctxdoc-*.md.tmp")
	if err != nil {
		return fmt.Errorf("contextdoc: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = os.Remove(tmpPath) // best-effort cleanup if rename fails
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("contextdoc: write temp %s: %w", tmpPath, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("contextdoc: chmod temp %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("contextdoc: close temp %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("contextdoc: rename %s → %s: %w", tmpPath, path, err)
	}
	return nil
}
