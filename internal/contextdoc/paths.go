// Package contextdoc manages per-parent-issue context documents that live
// outside the worktree. The directory layout is:
//
//	~/.symphony/context/<owner>/<repo>/<top-level-parent-issue-number>/
//	  _index.md                # parent issue summary
//	  <sub-issue-number>.md    # one file per sub-issue (flat, including grandchildren)
//
// The directory is read-only mounted into the sandbox so Claude can reference
// the context across runs without re-fetching the GitHub API every time
// (issue #261).
package contextdoc

import (
	"fmt"
	"path/filepath"
)

// indexFileName is the fixed filename used for the parent issue summary
// inside a context directory. Sub-issue files are named "<number>.md".
const indexFileName = "_index.md"

// Dir returns the absolute host path of the context directory for the given
// top-level parent issue. It does not create the directory; callers use
// EnsureDir when they want to materialize it on disk.
func Dir(home, owner, repo string, topLevelParent int) string {
	return filepath.Join(home, ".symphony", "context", owner, repo, fmt.Sprintf("%d", topLevelParent))
}

// IndexPath returns the absolute host path of the parent issue summary file
// (`_index.md`) inside the context directory.
func IndexPath(home, owner, repo string, topLevelParent int) string {
	return filepath.Join(Dir(home, owner, repo, topLevelParent), indexFileName)
}

// SubIssuePath returns the absolute host path of the markdown file for a
// single sub-issue inside the context directory of its top-level parent.
// The sub-issue may be a direct child or any descendant — every descendant
// is stored flat under the same top-level parent folder.
func SubIssuePath(home, owner, repo string, topLevelParent, subIssue int) string {
	return filepath.Join(Dir(home, owner, repo, topLevelParent), fmt.Sprintf("%d.md", subIssue))
}
