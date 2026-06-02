//go:build dev

package main

import (
	"io/fs"
	"os"
)

// docsFS returns an OS-backed FS rooted at docs/.
// Dev-only: requires running from the repository root so .md edits reflect immediately.
func docsFS() fs.FS {
	return os.DirFS("docs")
}
