package skillcache

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSync_CopiesAllowlistedSkills covers the happy path: an allowlist with
// two real skills produces a cache containing exactly those skill dirs,
// preserves file modes (executable bit), and writes a manifest.
func TestSync_CopiesAllowlistedSkills(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("# header\nfoo\nbar\n\n# trailing\n"),
		0o644,
	))
	mkSkill(t, host, "foo", map[string]string{"SKILL.md": "foo content", "scripts/run.sh": "#!/bin/sh\necho foo\n"})
	mkSkill(t, host, "bar", map[string]string{"SKILL.md": "bar content"})
	// Make foo's script executable so we can verify the bit is preserved.
	require.NoError(t, os.Chmod(filepath.Join(host, "foo", "scripts", "run.sh"), 0o755))

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)
	assert.Equal(t, []string{"bar", "foo"}, report.Allowed)
	assert.Equal(t, []string{"bar", "foo"}, sortedCopy(report.Copied))
	assert.Empty(t, report.Missing)
	assert.Empty(t, report.Pruned)

	// File contents copied.
	got, err := os.ReadFile(filepath.Join(cache, "foo", "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "foo content", string(got))

	// Executable bit preserved on the script.
	st, err := os.Stat(filepath.Join(cache, "foo", "scripts", "run.sh"))
	require.NoError(t, err)
	assert.NotZero(t, st.Mode().Perm()&0o100, "execute bit must survive copy so sandbox can run skill scripts")

	// Manifest written.
	mf, err := os.ReadFile(filepath.Join(cache, ManifestFile))
	require.NoError(t, err)
	assert.Contains(t, string(mf), "[allowed]")
	assert.Contains(t, string(mf), "foo")
}

// TestSync_MissingSkillIsSoftWarning ensures a stale allowlist entry (skill
// removed from the host) does not crash the daemon. It should land in
// Report.Missing and Sync should still return nil.
func TestSync_MissingSkillIsSoftWarning(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("does-not-exist\nreal\n"),
		0o644,
	))
	mkSkill(t, host, "real", map[string]string{"SKILL.md": "real"})

	report, err := Sync(repo, host, cache)
	require.NoError(t, err, "missing host skill must not be a hard error")
	assert.Equal(t, []string{"does-not-exist"}, report.Missing)
	assert.Equal(t, []string{"real"}, report.Copied)
}

// TestSync_PrunesStaleCacheEntries verifies that a skill removed from the
// allowlist is dropped from the cache on the next Sync. Without this, an
// operator who edits the allowlist would leak the old skill into the sandbox.
func TestSync_PrunesStaleCacheEntries(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	// Pre-populate cache with a stale skill not in the allowlist.
	require.NoError(t, os.MkdirAll(filepath.Join(cache, "stale"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cache, "stale", "SKILL.md"), []byte("old"), 0o644))

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("kept\n"),
		0o644,
	))
	mkSkill(t, host, "kept", map[string]string{"SKILL.md": "kept"})

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)
	assert.Equal(t, []string{"stale"}, report.Pruned)

	_, err = os.Stat(filepath.Join(cache, "stale"))
	assert.True(t, os.IsNotExist(err), "stale skill dir must be removed from cache")
}

// TestSync_RejectsPathSeparatorsInAllowlist guards against an allowlist entry
// like "../../etc" that would let a malicious entry escape hostSkillsDir.
func TestSync_RejectsPathSeparatorsInAllowlist(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("../escape\n"),
		0o644,
	))

	_, err := Sync(repo, host, cache)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "path separators not allowed")
}

// TestSync_MissingAllowlistIsHardError makes sure misconfiguration is loud:
// no allowlist file means the operator forgot to ship sandbox/skills.allowlist
// and the daemon should fail to start rather than silently producing an
// empty cache.
func TestSync_MissingAllowlistIsHardError(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	_, err := Sync(repo, host, cache)
	require.Error(t, err, "missing allowlist must fail-fast")
}

// mkSkill builds a fake skill directory tree: <host>/<name>/<relpath> for
// each entry in files. Used to keep tests free of hand-rolled MkdirAll/WriteFile
// boilerplate.
func mkSkill(t *testing.T, host, name string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(host, name, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
}

// TestSync_EvictsMissingSkillFromCache verifies that when a skill is listed in
// the allowlist but no longer exists on the host, any existing cache entry is
// removed. Without this, a deleted host skill would remain in the cache and the
// sandbox would continue using the stale copy.
func TestSync_EvictsMissingSkillFromCache(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	// Pre-populate cache as if skill was previously synced.
	require.NoError(t, os.MkdirAll(filepath.Join(cache, "zombie"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cache, "zombie", "SKILL.md"), []byte("stale copy"), 0o644))

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("zombie\nreal\n"),
		0o644,
	))
	// "zombie" does NOT exist on host; "real" does.
	mkSkill(t, host, "real", map[string]string{"SKILL.md": "real"})

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)

	assert.Equal(t, []string{"zombie"}, report.Missing, "deleted host skill must appear in Missing")
	assert.Equal(t, []string{"real"}, report.Copied)

	// Cache entry for the deleted host skill must be gone.
	_, statErr := os.Stat(filepath.Join(cache, "zombie"))
	assert.True(t, os.IsNotExist(statErr), "zombie cache dir must be evicted when host skill is deleted")
}

// TestSync_EvictsFileMaskedSkillFromCache covers the case where the host entry
// for an allowlisted skill is a file or symlink rather than a directory (e.g.,
// the operator accidentally created a file with the skill name). Any existing
// cache directory for that name should be removed and the skill recorded as
// Missing.
func TestSync_EvictsFileMaskedSkillFromCache(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	// Pre-populate cache as if skill was previously synced.
	require.NoError(t, os.MkdirAll(filepath.Join(cache, "masked"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cache, "masked", "SKILL.md"), []byte("old copy"), 0o644))

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("masked\n"),
		0o644,
	))
	// "masked" exists on host but as a file, not a directory.
	require.NoError(t, os.WriteFile(filepath.Join(host, "masked"), []byte("not a dir"), 0o644))

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)

	assert.Equal(t, []string{"masked"}, report.Missing, "file-masked skill must appear in Missing")
	assert.Empty(t, report.Copied)

	// Cache directory must be evicted even though host entry exists as a file.
	_, statErr := os.Stat(filepath.Join(cache, "masked"))
	assert.True(t, os.IsNotExist(statErr), "masked cache dir must be evicted when host entry is a file")
}

// TestSync_RepoSkillOverridesHostSkill verifies that when a skill directory
// exists at repoSandboxDir/skills/<name>/, it is used instead of the host
// skill at hostSkillsDir/<name>/. This is the fix for the bug where
// git.create-parent-issue referenced ~/code/my-boilerplate/ (host-specific
// path) instead of the repo's .github/ISSUE_TEMPLATE/ — by shipping the
// corrected SKILL.md inside sandbox/skills/, symphony takes ownership of the
// skill content and removes the dependency on external host paths.
func TestSync_RepoSkillOverridesHostSkill(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("myskill\n"),
		0o644,
	))
	// Host skill has the old, broken content (references ~/code/my-boilerplate/).
	mkSkill(t, host, "myskill", map[string]string{"SKILL.md": "host version - ~/code/my-boilerplate/..."})
	// In-repo skill has the fixed content (references .github/ISSUE_TEMPLATE/).
	mkSkill(t, filepath.Join(repo, RepoSkillsSubdir), "myskill", map[string]string{"SKILL.md": "repo version - .github/ISSUE_TEMPLATE/..."})

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)
	assert.Equal(t, []string{"myskill"}, report.Copied)
	assert.Equal(t, []string{"myskill"}, report.FromRepo, "in-repo skill must be listed in Report.FromRepo")

	got, err := os.ReadFile(filepath.Join(cache, "myskill", "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "repo version - .github/ISSUE_TEMPLATE/...", string(got),
		"in-repo skill must win over host skill")
}

// TestSync_RepoSkillUsedWithoutHostSkill ensures a skill defined only in the
// repo (no corresponding entry in ~/.claude/skills/) is still materialized.
func TestSync_RepoSkillUsedWithoutHostSkill(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("repoonly\n"),
		0o644,
	))
	// No host skill; only in-repo skill.
	mkSkill(t, filepath.Join(repo, RepoSkillsSubdir), "repoonly", map[string]string{"SKILL.md": "repo only content"})

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)
	assert.Equal(t, []string{"repoonly"}, report.Copied)
	assert.Equal(t, []string{"repoonly"}, report.FromRepo)
	assert.Empty(t, report.Missing)

	got, err := os.ReadFile(filepath.Join(cache, "repoonly", "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "repo only content", string(got))
}

// TestSync_HostSkillUsedWhenNoRepoOverride verifies backward compatibility:
// when no in-repo skill exists for a name, the host skill is used as before.
func TestSync_HostSkillUsedWhenNoRepoOverride(t *testing.T) {
	repo := t.TempDir()
	host := t.TempDir()
	cache := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(repo, AllowlistFile),
		[]byte("hostonly\n"),
		0o644,
	))
	mkSkill(t, host, "hostonly", map[string]string{"SKILL.md": "host only content"})
	// No in-repo skill for "hostonly".

	report, err := Sync(repo, host, cache)
	require.NoError(t, err)
	assert.Equal(t, []string{"hostonly"}, report.Copied)
	assert.Empty(t, report.FromRepo, "host skill must not appear in FromRepo")

	got, err := os.ReadFile(filepath.Join(cache, "hostonly", "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "host only content", string(got))
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
