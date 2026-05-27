package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// embedded shim must be non-empty zsh content — guards against an accidental
// `go:embed` directive that resolves to a zero-byte file (e.g. a removed
// source) which would still pass build but produce a broken shim at runtime.
func TestGhShimEmbedNonEmpty(t *testing.T) {
	if len(ghShim) == 0 {
		t.Fatal("embedded gh shim is empty")
	}
	if !bytes.HasPrefix(ghShim, []byte("#!/bin/zsh")) {
		t.Fatalf("embedded gh shim does not look like a zsh script; first 16 bytes: %q", ghShim[:min(len(ghShim), 16)])
	}
}

// InstallGhShim must create the dest directory and write the shim with mode
// 0755 when the dest is brand new — this is the cold-start case after the
// operator runs the daemon on a fresh host that has never seen `make
// install-sandbox`.
func TestInstallGhShim_FreshDest(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "fresh", "bin")
	if err := InstallGhShim(dst); err != nil {
		t.Fatalf("InstallGhShim: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, GhShimName))
	if err != nil {
		t.Fatalf("read materialized shim: %v", err)
	}
	if !bytes.Equal(got, ghShim) {
		t.Fatalf("materialized shim differs from embed; got %d bytes, want %d", len(got), len(ghShim))
	}
	info, err := os.Stat(filepath.Join(dst, GhShimName))
	if err != nil {
		t.Fatalf("stat materialized shim: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("materialized shim mode = %v, want 0755", info.Mode().Perm())
	}
}

// InstallGhShim must be a no-op when the existing file already matches the
// embedded content with the right mode. We assert that by capturing the file's
// mtime before/after — a rewrite would bump it. This matches `skillcache`'s
// "converge to expected state, do not churn unnecessarily" pattern.
func TestInstallGhShim_NoOpWhenIdentical(t *testing.T) {
	dst := t.TempDir()
	if err := InstallGhShim(dst); err != nil {
		t.Fatalf("first InstallGhShim: %v", err)
	}
	path := filepath.Join(dst, GhShimName)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after first install: %v", err)
	}
	// Sleep is intentionally avoided; we rely on mtime to be assigned by the
	// filesystem on the first write and only re-stamped if a second write
	// occurs. If the second call is a true no-op the mtime stays identical.
	if err := InstallGhShim(dst); err != nil {
		t.Fatalf("second InstallGhShim: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after second install: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("second InstallGhShim rewrote the file even though content matched (mtime %v -> %v)", before.ModTime(), after.ModTime())
	}
}

// InstallGhShim must overwrite an existing file whose content drifts from the
// embedded shim. This covers operator hand-edits and stale post-upgrade
// installs where the binary ships a newer shim than what's on disk.
func TestInstallGhShim_RewritesWhenContentDiffers(t *testing.T) {
	dst := t.TempDir()
	path := filepath.Join(dst, GhShimName)
	if err := os.WriteFile(path, []byte("#!/bin/zsh\n# stale content\n"), 0o755); err != nil {
		t.Fatalf("seed stale shim: %v", err)
	}
	if err := InstallGhShim(dst); err != nil {
		t.Fatalf("InstallGhShim: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after install: %v", err)
	}
	if !bytes.Equal(got, ghShim) {
		t.Fatalf("InstallGhShim did not overwrite stale content; got %d bytes", len(got))
	}
}

// InstallGhShim must repair mode bits when the file content matches but the
// mode is wrong (e.g. operator did `chmod 644` for some reason). Without
// execute bits the bwrap exec inside the sandbox fails.
func TestInstallGhShim_RewritesWhenModeWrong(t *testing.T) {
	dst := t.TempDir()
	path := filepath.Join(dst, GhShimName)
	if err := os.WriteFile(path, ghShim, 0o644); err != nil {
		t.Fatalf("seed shim with wrong mode: %v", err)
	}
	if err := InstallGhShim(dst); err != nil {
		t.Fatalf("InstallGhShim: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after install: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode not repaired: got %v want 0755", info.Mode().Perm())
	}
}

// InstallGhShim must surface a write error to the caller so the daemon can
// fail-fast at startup. We trigger this by passing a destDir that is actually
// a regular file: MkdirAll then returns "not a directory".
func TestInstallGhShim_ErrorPropagated(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed blocker file: %v", err)
	}
	// Passing a path *under* a regular file triggers MkdirAll to fail with
	// ENOTDIR.
	err := InstallGhShim(filepath.Join(blocker, "bin"))
	if err == nil {
		t.Fatal("InstallGhShim returned nil error when destDir is invalid")
	}
}
