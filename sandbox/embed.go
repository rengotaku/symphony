// Package sandbox embeds the runtime sandbox assets that are mandatory for the
// daemon to function, and materializes them into the host's sandbox directory
// at startup.
//
// Why embed instead of relying on `make install-sandbox`?
//
// The #416 `gh` PATH shim is *required* for github_api_calls accounting — it
// is the only point where every sandbox-issued `gh` invocation is captured.
// Treating it as an optional, operator-managed file (skipping the bind when
// the host dir is missing) silently breaks metrics and, worse, makes bwrap
// abort every pool spawn / bot_resume fallback (#419). Embedding the shim in
// the binary and materializing it at daemon startup gives the system a single
// source of truth (the binary), removes the implicit "you must remember to
// run make install-sandbox" prerequisite, and keeps the shim version pinned
// to the daemon version it ships with.
package sandbox

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

// GhShimName is the on-disk filename of the materialized gh PATH shim. The
// sandbox bwrap config (`internal/runner/sandbox.go::BuildWorkSandboxConfig`)
// expects it under `<sandboxBaseDir>/bin/`.
const GhShimName = "gh"

// ghShimMode is the file mode used when writing the shim. 0755 is required
// because the shim is invoked directly via PATH inside the sandbox.
const ghShimMode os.FileMode = 0o755

//go:embed bin/gh
var ghShim []byte

// InstallGhShim materializes the embedded gh shim under destDir so that
// `<destDir>/gh` always matches the binary's embedded copy.
//
// Behavior:
//   - destDir is created with 0755 if missing (parents included).
//   - If `<destDir>/gh` is already present and byte-identical to the embedded
//     content with mode 0755, the call is a no-op.
//   - Otherwise the shim is written atomically via a sibling temp file +
//     rename, with mode 0755.
//
// Errors from any of these steps are returned verbatim so the daemon can
// fail-fast at startup. We deliberately do not silently swallow errors here:
// a partially-installed shim would resurface as the #419 bwrap-abort symptom
// next time a pool spawns.
func InstallGhShim(destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", destDir, err)
	}
	dst := filepath.Join(destDir, GhShimName)
	if cur, err := os.ReadFile(dst); err == nil && bytes.Equal(cur, ghShim) {
		info, statErr := os.Stat(dst)
		if statErr == nil && info.Mode().Perm() == ghShimMode {
			return nil
		}
	}
	tmp, err := os.CreateTemp(destDir, GhShimName+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", destDir, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(ghShim); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Chmod(ghShimMode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		cleanup()
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, dst, err)
	}
	return nil
}
