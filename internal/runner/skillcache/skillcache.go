// Package skillcache materializes a versioned, reproducible copy of selected
// host skills under a persistent cache directory so that the sandbox bind
// surface is decoupled from live edits to ~/.claude/skills/.
//
// Why a cache and not a direct ro-bind of ~/.claude/skills/?
//
// Live-binding the host skill tree means any local edit to a skill file
// silently flows into the next bot run. That breaks reproducibility: a
// teammate (or the same operator on a different machine) gets different
// behavior depending on the host's skill state, and "git diff" of the
// symphony repo no longer captures all behavior changes that affect the bot.
//
// Sync(), called at daemon startup (and via a future `symphony refresh-sandbox`
// CLI), copies only allowlisted skill directories into a dedicated cache
// dir. The sandbox ro-binds the cache dir; live edits to ~/.claude/skills/
// are visible only after the operator explicitly re-runs Sync().
package skillcache

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AllowlistFile is the repo-versioned, line-oriented list of skill names that
// may be materialized into the sandbox cache. Lines starting with '#' and
// blank lines are ignored. One skill name per line; matches a directory under
// hostSkillsDir.
const AllowlistFile = "skills.allowlist"

// RepoSkillsSubdir is the subdirectory under repoSandboxDir where in-repo
// skill overrides live. When sandbox/skills/<name>/ exists in the installed
// sandbox, Sync uses it instead of ~/.claude/skills/<name>/, so symphony can
// version-control skill content alongside the daemon config.
const RepoSkillsSubdir = "skills"

// ManifestFile records what Sync() last copied. Operators / tests use this to
// verify that the cache is up to date relative to the allowlist; it is not
// consumed by sandbox.go (which only cares that the cache dir exists).
const ManifestFile = "MANIFEST"

// Sync materializes skills listed in <repoSandboxDir>/skills.allowlist by
// copying each <hostSkillsDir>/<name>/ directory into <cacheDir>/<name>/.
//
// Cache hygiene:
//   - Skill directories present in the cache but no longer in the allowlist
//     are removed (so dropping a skill from the allowlist takes effect on
//     the next Sync).
//   - File modes are preserved so script execute bits survive the copy.
//   - Symlinks inside skills are resolved and stored as regular files; this
//     keeps the cache self-contained for the bind mount (the sandbox does
//     not have access to whatever the symlink originally pointed to).
//
// Errors:
//   - Missing allowlist file is a hard error (fail-fast at daemon startup
//     rather than silently producing an empty cache).
//   - Missing host skill directory for an allowlisted name is a soft warning:
//     it is recorded in the returned report and skipped, so a stale
//     allowlist entry does not crash the daemon. This trade-off matches
//     symphony's "fail-soft on optional inputs, fail-hard on required ones"
//     pattern.
//
// Returns a Report describing what happened so the daemon can log a single
// structured line at startup.
func Sync(repoSandboxDir, hostSkillsDir, cacheDir string) (Report, error) {
	allowed, err := readAllowlist(filepath.Join(repoSandboxDir, AllowlistFile))
	if err != nil {
		return Report{}, fmt.Errorf("read allowlist: %w", err)
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return Report{}, fmt.Errorf("mkdir cache: %w", err)
	}

	var report Report
	report.Allowed = allowed

	for _, name := range allowed {
		// In-repo skill (repoSandboxDir/skills/<name>/) takes precedence over
		// the host skill (~/.claude/skills/<name>/). This lets symphony version-
		// control skill content so "git diff" captures all bot behaviour changes.
		repoSrc := filepath.Join(repoSandboxDir, RepoSkillsSubdir, name)
		hostSrc := filepath.Join(hostSkillsDir, name)
		src, fromRepo := pickSkillSrc(repoSrc, hostSrc)

		dst := filepath.Join(cacheDir, name)
		if src == "" {
			report.Missing = append(report.Missing, name)
			if err := os.RemoveAll(dst); err != nil {
				return report, fmt.Errorf("evict missing %s: %w", dst, err)
			}
			continue
		}
		// Replace existing destination atomically-ish: remove then copy.
		// Skill content is small (KB-scale), so the simplicity of "wipe and
		// re-copy" outweighs the benefit of mtime-based incremental sync.
		if err := os.RemoveAll(dst); err != nil {
			return report, fmt.Errorf("remove stale %s: %w", dst, err)
		}
		if err := copyTree(src, dst); err != nil {
			return report, fmt.Errorf("copy %s: %w", name, err)
		}
		report.Copied = append(report.Copied, name)
		if fromRepo {
			report.FromRepo = append(report.FromRepo, name)
		}
	}

	// Prune cache entries no longer in the allowlist so a removed skill
	// disappears from the sandbox on next daemon restart.
	if pruned, err := pruneStale(cacheDir, allowed); err != nil {
		return report, fmt.Errorf("prune stale: %w", err)
	} else {
		report.Pruned = pruned
	}

	if err := writeManifest(cacheDir, report); err != nil {
		return report, fmt.Errorf("write manifest: %w", err)
	}
	return report, nil
}

// Report describes the outcome of a Sync() call. The daemon serializes a
// summary into its startup log; tests assert on the slices.
type Report struct {
	Allowed  []string // every name listed in the allowlist (sorted)
	Copied   []string // names that were successfully copied this run
	Missing  []string // names in the allowlist with no skill dir (repo or host)
	Pruned   []string // names removed from the cache (no longer allowlisted)
	FromRepo []string // subset of Copied that came from repoSandboxDir/skills/
}

// pickSkillSrc returns the source directory to use for a skill and whether it
// came from the in-repo skills directory. repoSrc is checked first; hostSrc
// is used as a fallback. Returns ("", false) when neither exists as a dir.
func pickSkillSrc(repoSrc, hostSrc string) (src string, fromRepo bool) {
	if info, err := os.Stat(repoSrc); err == nil && info.IsDir() {
		return repoSrc, true
	}
	if info, err := os.Stat(hostSrc); err == nil && info.IsDir() {
		return hostSrc, false
	}
	return "", false
}

func readAllowlist(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	seen := make(map[string]struct{})
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Defensive: reject path separators so an entry like
		// "evil/../../etc" cannot escape hostSkillsDir at copy time.
		if strings.ContainsAny(line, "/\\") {
			return nil, fmt.Errorf("invalid skill name %q: path separators not allowed", line)
		}
		if _, dup := seen[line]; dup {
			continue
		}
		seen[line] = struct{}{}
		out = append(out, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// copyTree walks src and replicates regular files, directories, and symlinks
// to dst, preserving file modes (so executable scripts remain executable in
// the cache). Symlinks are dereferenced because the sandbox bind exposes
// only the cache dir; an unresolved symlink target would not be reachable.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		target := filepath.Join(dst, rel)

		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}

		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o100) // ensure dir is traversable
		case info.Mode()&os.ModeSymlink != 0:
			// Resolve and copy the symlink target as a regular file so the
			// sandbox does not need access to whatever lives outside the
			// cache dir.
			resolved, evalErr := filepath.EvalSymlinks(path)
			if evalErr != nil {
				return fmt.Errorf("resolve symlink %s: %w", path, evalErr)
			}
			rinfo, rerr := os.Stat(resolved)
			if rerr != nil {
				return fmt.Errorf("stat symlink target %s: %w", resolved, rerr)
			}
			if rinfo.IsDir() {
				return copyTree(resolved, target)
			}
			return copyFile(resolved, target, rinfo.Mode())
		default:
			return copyFile(path, target, info.Mode())
		}
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return nil
}

// pruneStale removes any direct child of cacheDir whose name is not in
// allowed and is not the manifest file. Returns the names removed.
func pruneStale(cacheDir string, allowed []string) ([]string, error) {
	keep := make(map[string]struct{}, len(allowed))
	for _, n := range allowed {
		keep[n] = struct{}{}
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil, err
	}
	var pruned []string
	for _, e := range entries {
		name := e.Name()
		if name == ManifestFile {
			continue
		}
		if _, ok := keep[name]; ok {
			continue
		}
		if err := os.RemoveAll(filepath.Join(cacheDir, name)); err != nil {
			return pruned, err
		}
		pruned = append(pruned, name)
	}
	sort.Strings(pruned)
	return pruned, nil
}

func writeManifest(cacheDir string, r Report) error {
	var sb strings.Builder
	sb.WriteString("# symphony sandbox skill cache manifest\n")
	sb.WriteString("# regenerated by internal/runner/skillcache.Sync()\n\n")
	sb.WriteString("[allowed]\n")
	for _, n := range r.Allowed {
		sb.WriteString(n + "\n")
	}
	if len(r.FromRepo) > 0 {
		sb.WriteString("\n[from_repo]\n")
		for _, n := range r.FromRepo {
			sb.WriteString(n + "\n")
		}
	}
	if len(r.Missing) > 0 {
		sb.WriteString("\n[missing_on_host]\n")
		for _, n := range r.Missing {
			sb.WriteString(n + "\n")
		}
	}
	return os.WriteFile(filepath.Join(cacheDir, ManifestFile), []byte(sb.String()), 0o644)
}
