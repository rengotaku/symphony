package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"symphony/internal/config"
)

// buildBwrapArgsForTest fails the test if buildBwrapArgs returns an error
// and auto-fills EventsLogPath with a stable dummy path when the test did
// not set one. #201 promoted EventsLogPath to a required field; tests that
// exercise other sandbox config knobs do not care which exact log file is
// used, so the helper centralizes the boilerplate.
func buildBwrapArgsForTest(t *testing.T, cfg WorkSandboxConfig) []string {
	t.Helper()
	if cfg.EventsLogPath == "" {
		cfg.EventsLogPath = "/tmp/symphony-test-events.jsonl"
	}
	args, err := buildBwrapArgs(cfg)
	if err != nil {
		t.Fatalf("buildBwrapArgs: %v", err)
	}
	return args
}

func TestBuildBwrapArgs_CoreBindings(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath:   "/home/user/repos/proj--issue1",
		ProxyEnvVars:   []string{"HTTPS_PROXY=http://127.0.0.1:9000", "HTTP_PROXY=http://127.0.0.1:9000", "NO_PROXY=localhost,127.0.0.1"},
		SandboxGHToken: "ghs_install_token",
		Home:           "/home/user",
		ContextFile:    "/tmp/symphony-context-rengotaku-dotfiles-ubuntu-1-1234567890.md",
	}
	args := buildBwrapArgsForTest(t, cfg)

	// Convert to map for easier lookup
	argStr := strings.Join(args, " ")

	tests := []struct {
		name    string
		want    string
		present bool
	}{
		{"unshare-all", "--unshare-all", true},
		{"share-net", "--share-net", true},
		{"ro-bind /usr", "--ro-bind /usr /usr", true},
		{"symlink bin", "--symlink usr/bin /bin", true},
		{"symlink lib", "--symlink usr/lib /lib", true},
		{"symlink lib64", "--symlink usr/lib64 /lib64", true},
		{"symlink sbin", "--symlink usr/sbin /sbin", true},
		{"proc", "--proc /proc", true},
		{"dev", "--dev /dev", true},
		{"tmpfs", "--tmpfs /tmp", true},
		{"ssl certs", "--ro-bind /etc/ssl /etc/ssl", true},
		{"local bind", "--ro-bind /home/user/.local /home/user/.local", true},
		{"credentials.json ro-bind", "--ro-bind-try /home/user/.claude/.credentials.json /home/user/.claude/.credentials.json", true},
		{"worktree bind", "--bind /home/user/repos/proj--issue1 /home/user/repos/proj--issue1", true},
		{"chdir", "--chdir /home/user/repos/proj--issue1", true},
		{"clearenv", "--clearenv", true},
		{"HOME env", "--setenv HOME /home/user", true},
		{"GH_TOKEN", "--setenv GH_TOKEN ghs_install_token", true},
		{"no ANTHROPIC_API_KEY", "--setenv ANTHROPIC_API_KEY", false},
		{"HTTPS_PROXY", "--setenv HTTPS_PROXY http://127.0.0.1:9000", true},
		{"HTTP_PROXY", "--setenv HTTP_PROXY http://127.0.0.1:9000", true},
		{"NO_PROXY", "--setenv NO_PROXY localhost,127.0.0.1", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Contains(argStr, tc.want)
			if got != tc.present {
				t.Errorf("arg %q: present=%v, want %v\nfull args: %s", tc.want, got, tc.present, argStr)
			}
		})
	}
}

func TestBuildBwrapArgs_BlockedPaths(t *testing.T) {
	home := "/home/user"
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-rengotaku-dotfiles-ubuntu-1-1234567890.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// DL13: these directories must not be bulk-bound into the sandbox (same source and dest)
	// Note: individual files from ~/.config/symphony/sandbox/ may be bound to ~/.claude/
	bulkBlocked := []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".config", "symphony"),
	}
	for _, path := range bulkBlocked {
		// Check for bulk bind: source and dest are the same path
		if strings.Contains(argStr, path+" "+path) {
			t.Errorf("blocked path %q must not be bulk-bound in bwrap args:\n%s", path, argStr)
		}
	}

	// ~/.claude as a bulk bind is NOT allowed; only specific files are ro-bind-try
	claudeDir := filepath.Join(home, ".claude")
	if strings.Contains(argStr, "--ro-bind "+claudeDir+" "+claudeDir) ||
		strings.Contains(argStr, "--bind "+claudeDir+" "+claudeDir) {
		t.Errorf("~/.claude must not be bulk-bound (only individual files allowed):\n%s", argStr)
	}
}

func TestBuildBwrapArgs_SandboxConfigFiles(t *testing.T) {
	home := "/home/user"
	sandboxDir := filepath.Join(home, ".config", "symphony", "sandbox")
	claudeMd := filepath.Join(sandboxDir, "CLAUDE.md")
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-rengotaku-dotfiles-ubuntu-1-1234567890.md",
		ClaudeMdPath: claudeMd,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// ClaudeMdPath must be hard-bound to ~/.claude/CLAUDE.md (--ro-bind, not --ro-bind-try)
	wantCLAUDE := "--ro-bind " + claudeMd + " " + filepath.Join(home, ".claude", "CLAUDE.md")
	if !strings.Contains(argStr, wantCLAUDE) {
		t.Errorf("sandbox CLAUDE.md binding missing, want %q in args:\n%s", wantCLAUDE, argStr)
	}

	// sandbox settings.json must be hard-bound to ~/.claude/settings.json (--ro-bind, not --ro-bind-try)
	wantSettings := "--ro-bind " + filepath.Join(sandboxDir, "settings.json") + " " + filepath.Join(home, ".claude", "settings.json")
	if !strings.Contains(argStr, wantSettings) {
		t.Errorf("sandbox settings.json binding missing, want %q in args:\n%s", wantSettings, argStr)
	}

	// sandbox hooks/ must be hard-bound to ~/.claude/hooks (settings.json の hook command が参照)
	wantHooks := "--ro-bind " + filepath.Join(sandboxDir, "hooks") + " " + filepath.Join(home, ".claude", "hooks")
	if !strings.Contains(argStr, wantHooks) {
		t.Errorf("sandbox hooks binding missing, want %q in args:\n%s", wantHooks, argStr)
	}
}

func TestBuildBwrapArgs_ClaudeMdPath_UnifiedBind(t *testing.T) {
	// #77: coding flow and bot flow both bind the single
	// <sandbox>/CLAUDE.md onto ~/.claude/CLAUDE.md. There are no
	// per-mode CLAUDE-<mode>.md files anymore.
	home := "/home/user"
	guest := filepath.Join(home, ".claude", "CLAUDE.md")
	sandboxDir := filepath.Join(home, ".config", "symphony", "sandbox")
	path := filepath.Join(sandboxDir, "CLAUDE.md")

	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-test.md",
		ClaudeMdPath: path,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	want := "--ro-bind " + path + " " + guest
	if !strings.Contains(argStr, want) {
		t.Errorf("CLAUDE.md bind missing, want %q in args:\n%s", want, argStr)
	}
}

func TestBuildBwrapArgs_NeverBindsRoleMdInsideRulesDir(t *testing.T) {
	// Defense for #52: bwrap cannot create new files under an already
	// ro-bound parent (RulesDir). buildBwrapArgs must therefore never
	// attempt to bind anything onto ~/.claude/rules/role.md. #77 removed
	// the per-mode CLAUDE files but the underlying constraint still holds.
	home := "/home/user"
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-test.md",
		RulesDir:     "/home/user/.config/symphony/sandbox/rules",
		ClaudeMdPath: "/home/user/.config/symphony/sandbox/CLAUDE.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	guestRoleMd := filepath.Join(home, ".claude", "rules", "role.md")
	if strings.Contains(argStr, guestRoleMd) {
		t.Errorf("role.md must not be bound under ro-bound rules dir (#52), got args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_SymphonyEventLog(t *testing.T) {
	home := "/home/user"
	eventsLog := "/home/user/.config/symphony/logs/PVTI_abc-1234567890-events.jsonl"
	cfg := WorkSandboxConfig{
		WorktreePath:  "/home/user/repos/proj--issue1",
		Home:          home,
		ContextFile:   "/tmp/symphony-context-test.md",
		EventsLogPath: eventsLog,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// EventsLogPath must be rw-bound so the hook script writes directly into logs/
	wantBind := "--bind " + eventsLog + " " + eventsLog
	if !strings.Contains(argStr, wantBind) {
		t.Errorf("events log bind missing, want %q in args:\n%s", wantBind, argStr)
	}

	// SYMPHONY_EVENT_LOG must point to the same path
	wantEnv := "--setenv SYMPHONY_EVENT_LOG " + eventsLog
	if !strings.Contains(argStr, wantEnv) {
		t.Errorf("SYMPHONY_EVENT_LOG missing, want %q in args:\n%s", wantEnv, argStr)
	}
}

func TestBuildBwrapArgs_ClaudeProjectsDir(t *testing.T) {
	home := "/home/user"
	cwdHash := filepath.Join(home, ".claude", "projects", "-home-user-repos-proj--feat-issue-1-deadbeef")
	cfg := WorkSandboxConfig{
		WorktreePath:      "/home/user/repos/proj--feat-issue-1-deadbeef",
		Home:              home,
		ContextFile:       "/tmp/symphony-context-test.md",
		ClaudeProjectsDir: cwdHash,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// rw-bind so claude can write JSONL transcripts
	wantBind := "--bind " + cwdHash + " " + cwdHash
	if !strings.Contains(argStr, wantBind) {
		t.Errorf("ClaudeProjectsDir bind missing, want %q in args:\n%s", wantBind, argStr)
	}

	// DL13: must NOT bulk-bind ~/.claude/projects (only the per-thread subdir)
	bulkProjects := filepath.Join(home, ".claude", "projects")
	if strings.Contains(argStr, "--bind "+bulkProjects+" "+bulkProjects) ||
		strings.Contains(argStr, "--ro-bind "+bulkProjects+" "+bulkProjects) {
		t.Errorf("~/.claude/projects must not be bulk-bound (DL13):\n%s", argStr)
	}
}

// TestBuildBwrapArgs_EmptyOptionalFields_NoOptBinds verifies the #77 contract
// that empty WorkSandboxConfig fields never emit a --bind or --setenv. Both
// the coding flow and the bot flow build the config via
// BuildWorkSandboxConfig; absent inputs must round-trip into absent mounts so
// the two flows can share the same data-driven sandbox spec without a
// kind/mode discriminator.
func TestBuildBwrapArgs_EmptyOptionalFields_NoOptBinds(t *testing.T) {
	home := "/home/user"
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-test.md",
		ClaudeMdPath: "/home/user/.config/symphony/sandbox/CLAUDE.md",
		// All optional fields deliberately left empty.
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	cases := []struct {
		field   string
		probe   string
		message string
	}{
		{"ClaudeProjectsDir", ".claude/projects/", "claude projects bind"},
		{"RulesDir", "--ro-bind /home/user/.claude/rules", "rules dir bind"},
		{"SkillCacheDir", "--ro-bind /home/user/.claude/skills", "skill cache bind"},
		// EventsLogPath is no longer optional (#201). The helper fills a dummy
		// value, so its presence is asserted in the dedicated test below.
		{"StopAttemptsPath", "SYMPHONY_STOP_ATTEMPTS_FILE", "stop attempts env"},
		{"StopMaxAttempts", "SYMPHONY_STOP_MAX_ATTEMPTS", "stop max attempts env"},
		{"ActionLogPath", "SYMPHONY_ACTION_LOG", "action log env"},
		{"NoActionFlagPath", "SYMPHONY_NO_ACTION_FLAG", "no-action flag env"},
		{"GitAuthorName", "GIT_AUTHOR_NAME", "git author name env"},
		{"GitAuthorEmail", "GIT_AUTHOR_EMAIL", "git author email env"},
		{"MiseTrustedConfigPaths", "MISE_TRUSTED_CONFIG_PATHS", "mise trusted env"},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			if strings.Contains(argStr, tc.probe) {
				t.Errorf("%s present when %s is empty:\n%s", tc.message, tc.field, argStr)
			}
		})
	}
}

// TestClaudeProjectsDirFor_ReplacesSlashesAndDots is a direct unit test for
// the encoding helper in this package. The bot package has its own copy
// (bot.ClaudeProjectsDir) intentionally so the runner doesn't depend on
// the bot; that means each copy needs its own regression coverage so they
// don't silently drift. Issue #114: '.' must be replaced for ~/.symphony/
// worktrees to round-trip.
func TestClaudeProjectsDirFor_ReplacesSlashesAndDots(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "u")

	got := claudeProjectsDirFor(home, "/home/u/Workspace/repo/wt")
	want := filepath.Join(home, ".claude", "projects", "-home-u-Workspace-repo-wt")
	if got != want {
		t.Errorf("slash-only path encoded wrong:\n got=%q\nwant=%q", got, want)
	}

	got = claudeProjectsDirFor(home, "/home/u/.symphony/repo/wt")
	want = filepath.Join(home, ".claude", "projects", "-home-u--symphony-repo-wt")
	if got != want {
		t.Errorf("dotted path encoded wrong (issue #114 regression):\n got=%q\nwant=%q", got, want)
	}
}

func TestBuildBwrapArgs_ClaudeProjectsDir_Empty(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// When unset, no bind for any path containing "/.claude/projects/"
	if strings.Contains(argStr, ".claude/projects") {
		t.Errorf("expected no claude/projects bind when ClaudeProjectsDir empty:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_RefusesEmptyEventsLogPath(t *testing.T) {
	// #201: EventsLogPath は必須。空のまま spawn しようとすると log-event.sh が
	// $PWD/.symphony-events.jsonl にフォールバックして bot worktree を dirty 化し、
	// impl の起動を止めてしまうため、ここで sentinel error を返して失敗させる。
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
		// EventsLogPath intentionally empty.
	}
	_, err := buildBwrapArgs(cfg)
	if !errors.Is(err, ErrEventsLogPathRequired) {
		t.Fatalf("buildBwrapArgs(empty EventsLogPath) = %v, want ErrEventsLogPathRequired", err)
	}
}

func TestBuildBwrapArgs_ContextFile(t *testing.T) {
	home := "/home/user"
	contextFile := "/tmp/symphony-context-rengotaku-dotfiles-ubuntu-42-1234567890.md"

	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  contextFile,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// Context file must be ro-bind (hard) so Claude can read it inside the sandbox /tmp
	want := "--ro-bind " + contextFile + " " + contextFile
	if !strings.Contains(argStr, want) {
		t.Errorf("context file binding missing, want %q in args:\n%s", want, argStr)
	}
}

func TestBuildBwrapArgs_ContextDocsDir(t *testing.T) {
	home := "/home/user"
	docsDir := "/home/user/.symphony/context/owner/repo/216"

	// Present → ro-bind appears
	cfg := WorkSandboxConfig{
		WorktreePath:   "/home/user/repos/proj",
		Home:           home,
		ContextFile:    "/tmp/symphony-context-test.md",
		ContextDocsDir: docsDir,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")
	want := "--ro-bind " + docsDir + " " + docsDir
	if !strings.Contains(argStr, want) {
		t.Errorf("context docs ro-bind missing, want %q in args:\n%s", want, argStr)
	}

	// Empty → no mention of the path
	cfg.ContextDocsDir = ""
	args = buildBwrapArgsForTest(t, cfg)
	argStr = strings.Join(args, " ")
	if strings.Contains(argStr, "/.symphony/context/") {
		t.Errorf("empty ContextDocsDir should not produce a bind, got args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_PATH(t *testing.T) {
	cfg := WorkSandboxConfig{Home: "/home/user", ContextFile: "/tmp/symphony-context-test.md"}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if !strings.Contains(argStr, "/home/user/.local/bin") {
		t.Errorf("PATH should include ~/.local/bin, got args:\n%s", argStr)
	}
	if !strings.Contains(argStr, "/home/user/.local/share/mise/shims") {
		t.Errorf("PATH should include mise shims, got args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_CacheDirs_ExistingDirBound(t *testing.T) {
	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "go", "pkg", "mod")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		Home:        tmp,
		CacheDirs:   []string{"go/pkg/mod", ".cache/go-build"},
		ContextFile: "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// existing dir should be bound
	if !strings.Contains(argStr, "--bind "+cacheDir+" "+cacheDir) {
		t.Errorf("existing cache dir %q should be bound, got args:\n%s", cacheDir, argStr)
	}
	// non-existent dir should NOT appear
	missingDir := filepath.Join(tmp, ".cache", "go-build")
	if strings.Contains(argStr, missingDir) {
		t.Errorf("non-existent cache dir %q should not appear in args:\n%s", missingDir, argStr)
	}
}

func TestBuildBwrapArgs_CacheDirs_EmptySkipsAllCaches(t *testing.T) {
	tmp := t.TempDir()
	cfg := WorkSandboxConfig{
		Home:        tmp,
		CacheDirs:   []string{},
		ContextFile: "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// no cache dirs should appear
	for _, rel := range []string{"go/pkg/mod", ".cache/go-build", ".npm", ".cache/pip"} {
		dir := filepath.Join(tmp, rel)
		if strings.Contains(argStr, dir) {
			t.Errorf("cache dir %q should not appear when CacheDirs is empty:\n%s", dir, argStr)
		}
	}
}

func TestBuildBwrapArgs_RoBinds_PlainDir(t *testing.T) {
	tmp := t.TempDir()
	configMise := filepath.Join(tmp, ".config", "mise")
	if err := os.MkdirAll(configMise, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		Home:        tmp,
		RoBinds:     []string{".config/mise"},
		ContextFile: "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if !strings.Contains(argStr, "--ro-bind "+configMise+" "+configMise) {
		t.Errorf("plain dir should be ro-bound, got args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_RoBinds_SymlinkResolved(t *testing.T) {
	tmp := t.TempDir()

	// Create real target dir
	realTarget := filepath.Join(tmp, "dotfiles", "rules")
	if err := os.MkdirAll(realTarget, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create symlink: ~/.claude/rules -> dotfiles/rules
	claudeDir := filepath.Join(tmp, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(claudeDir, "rules")
	guestPath := symlinkPath
	if err := os.Symlink(realTarget, symlinkPath); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		Home:        tmp,
		RoBinds:     []string{".claude/rules"},
		ContextFile: "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// Should use real target as host, original path as guest
	if !strings.Contains(argStr, "--ro-bind "+realTarget+" "+guestPath) {
		t.Errorf("symlink should be resolved to real target, got args:\n%s", argStr)
	}
	// Should NOT use the symlink path as host
	if strings.Contains(argStr, "--ro-bind "+symlinkPath+" "+guestPath) {
		t.Errorf("symlink path should not appear as host in ro-bind, got args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_RoBinds_MissingPathSkipped(t *testing.T) {
	tmp := t.TempDir()

	cfg := WorkSandboxConfig{
		Home:        tmp,
		RoBinds:     []string{".config/mise", ".claude/rules"},
		ContextFile: "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// Neither path exists — neither should appear
	for _, rel := range []string{".config/mise", ".claude/rules"} {
		path := filepath.Join(tmp, rel)
		if strings.Contains(argStr, path) {
			t.Errorf("non-existent path %q should be skipped, got args:\n%s", path, argStr)
		}
	}
}

func TestResolveSymlinkTargets(t *testing.T) {
	tmp := t.TempDir()

	// Create container with .worktrees.json
	container := filepath.Join(tmp, "myrepo")
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create main worktree with node_modules
	mainWT := filepath.Join(container, "main")
	nodeModules := filepath.Join(mainWT, "node_modules")
	if err := os.MkdirAll(nodeModules, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create feature worktree with symlink node_modules -> ../main/node_modules
	featWT := filepath.Join(container, "myrepo--feat-issue-1-abc")
	if err := os.MkdirAll(featWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../main/node_modules", filepath.Join(featWT, "node_modules")); err != nil {
		t.Fatal(err)
	}

	// Write .worktrees.json
	wtJSON := `{"_config":{"symlink_candidates":["node_modules",".env"]}}`
	if err := os.WriteFile(filepath.Join(container, ".worktrees.json"), []byte(wtJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	targets := resolveSymlinkTargets(featWT)

	if len(targets) != 1 {
		t.Fatalf("expected 1 target (node_modules), got %d: %v", len(targets), targets)
	}
	if targets[0] != nodeModules {
		t.Errorf("expected %q, got %q", nodeModules, targets[0])
	}
}

func TestResolveSymlinkTargets_RejectsEscapingTarget(t *testing.T) {
	tmp := t.TempDir()

	// container/feat-1 with a symlink that escapes the container directory.
	container := filepath.Join(tmp, "container")
	featWT := filepath.Join(container, "feat-1")
	if err := os.MkdirAll(featWT, 0o755); err != nil {
		t.Fatal(err)
	}

	// Outside-container target that exists on host (simulates ~/.ssh, /etc, ...)
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	// Symlink from worktree to outside (../outside resolves to tmp/outside, sibling of container)
	if err := os.Symlink("../../outside", filepath.Join(featWT, "secrets")); err != nil {
		t.Fatal(err)
	}

	wtJSON := `{"_config":{"symlink_candidates":["secrets"]}}`
	if err := os.WriteFile(filepath.Join(container, ".worktrees.json"), []byte(wtJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	targets := resolveSymlinkTargets(featWT)
	if len(targets) != 0 {
		t.Errorf("escaping target must be rejected, got %v", targets)
	}
}

func TestResolveSymlinkTargets_NoWorktreesJSON(t *testing.T) {
	tmp := t.TempDir()
	worktree := filepath.Join(tmp, "repo", "repo--feat-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}

	targets := resolveSymlinkTargets(worktree)
	if len(targets) != 0 {
		t.Errorf("expected no targets when .worktrees.json absent, got %v", targets)
	}
}

func TestReadGitdirFromWorktree_absolutePath(t *testing.T) {
	dir := t.TempDir()
	gitdir := "/some/repo/.git/worktrees/feat"
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readGitdirFromWorktree(dir)
	if got != gitdir {
		t.Errorf("got %q, want %q", got, gitdir)
	}
}

func TestReadGitdirFromWorktree_relativePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ../../.git/worktrees/feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readGitdirFromWorktree(dir)
	want := filepath.Clean(filepath.Join(dir, "..", "..", ".git", "worktrees", "feat"))
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadGitdirFromWorktree_noGitFile(t *testing.T) {
	dir := t.TempDir()
	if got := readGitdirFromWorktree(dir); got != "" {
		t.Errorf("expected empty string, got %q", got)
	}
}

func TestReadGitdirFromWorktree_notGitdirLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("HEAD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readGitdirFromWorktree(dir); got != "" {
		t.Errorf("expected empty string for non-gitdir content, got %q", got)
	}
}

func TestReadCommondir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readCommondir(dir)
	want := filepath.Clean(filepath.Join(dir, "..", ".."))
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadCommondir_missing(t *testing.T) {
	dir := t.TempDir()
	if got := readCommondir(dir); got != "" {
		t.Errorf("expected empty string, got %q", got)
	}
}

func TestIsWithinDir(t *testing.T) {
	cases := []struct {
		path, dir string
		want      bool
	}{
		{"/a/b/c", "/a/b", true},
		{"/a/b", "/a/b", true},
		{"/a/bc", "/a/b", false},
		{"/a", "/a/b", false},
		{"/etc/passwd", "/a/b", false},
	}
	for _, tc := range cases {
		got := isWithinDir(tc.path, tc.dir)
		if got != tc.want {
			t.Errorf("isWithinDir(%q, %q) = %v, want %v", tc.path, tc.dir, got, tc.want)
		}
	}
}

func TestBuildBwrapArgs_bindsGitdirWhenPresent(t *testing.T) {
	// Layout:
	//   container/worktree/.git  → "gitdir: <container>/main/.git/worktrees/feat"
	//   container/main/.git/worktrees/feat/commondir → "../../"
	//   container/main/.git/   (commondir target)
	container := t.TempDir()
	worktree := filepath.Join(container, "worktree")
	gitdirPath := filepath.Join(container, "main", ".git", "worktrees", "feat")
	commonPath := filepath.Join(container, "main", ".git")

	for _, d := range []string{worktree, gitdirPath, commonPath} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitdirPath+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdirPath, "commondir"), []byte("../../\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		WorktreePath: worktree,
		Home:         t.TempDir(),
		ContextFile:  "/tmp/ctx",
	}
	args := buildBwrapArgsForTest(t, cfg)

	assertBind := func(path string) {
		t.Helper()
		for i := 0; i+2 < len(args); i++ {
			if args[i] == "--bind" && args[i+1] == path && args[i+2] == path {
				return
			}
		}
		t.Errorf("expected --bind %q %q in args, not found; args=%v", path, path, args)
	}
	assertBind(gitdirPath)
	assertBind(commonPath)
}

func TestBuildBwrapArgs_skipsGitdirOutsideContainer(t *testing.T) {
	container := t.TempDir()
	worktree := filepath.Join(container, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	// .git points outside the container — should be rejected by the security check
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: /etc/shadow\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		WorktreePath: worktree,
		Home:         t.TempDir(),
		ContextFile:  "/tmp/ctx",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if strings.Contains(argStr, "/etc/shadow") {
		t.Errorf("should not bind path outside container: /etc/shadow found in args:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_RulesDir_BoundOntoClaudeRules(t *testing.T) {
	home := "/home/user"
	rulesDir := "/home/user/.config/symphony/sandbox/rules"
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         home,
		ContextFile:  "/tmp/symphony-context-test.md",
		RulesDir:     rulesDir,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// Repo-versioned rules dir mounts onto ~/.claude/rules so CLAUDE.md
	// @import lines resolve identically to the host layout.
	want := "--ro-bind " + rulesDir + " " + filepath.Join(home, ".claude", "rules")
	if !strings.Contains(argStr, want) {
		t.Errorf("rules dir bind missing, want %q in args:\n%s", want, argStr)
	}
}

func TestBuildBwrapArgs_RulesDir_EmptySkipsBind(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if strings.Contains(argStr, "/home/user/.claude/rules") {
		t.Errorf("no rules bind expected when RulesDir empty:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_SkillCacheDir_BoundOntoClaudeSkills(t *testing.T) {
	home := "/home/user"
	cacheDir := "/home/user/.config/symphony/sandbox-cache/skills"
	cfg := WorkSandboxConfig{
		WorktreePath:  "/home/user/repos/proj--issue1",
		Home:          home,
		ContextFile:   "/tmp/symphony-context-test.md",
		SkillCacheDir: cacheDir,
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	// Cache dir (not ~/.claude/skills/) is bound so live host edits never
	// affect bot runs — reproducibility matches repo state, not host state.
	want := "--ro-bind " + cacheDir + " " + filepath.Join(home, ".claude", "skills")
	if !strings.Contains(argStr, want) {
		t.Errorf("skill cache bind missing, want %q in args:\n%s", want, argStr)
	}

	// Defense: the live host skills dir must NOT be bound directly.
	hostSkills := filepath.Join(home, ".claude", "skills")
	if strings.Contains(argStr, "--ro-bind "+hostSkills+" "+hostSkills) {
		t.Errorf("~/.claude/skills must not be bulk-bound directly (use cache):\n%s", argStr)
	}
}

func TestBuildBwrapArgs_SkillCacheDir_EmptySkipsBind(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if strings.Contains(argStr, "/home/user/.claude/skills") {
		t.Errorf("no skills bind expected when SkillCacheDir empty:\n%s", argStr)
	}
}

func TestBuildBwrapArgs_MiseTrustedConfigPaths(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath:           "/home/user/repos/proj--issue1",
		Home:                   "/home/user",
		ContextFile:            "/tmp/symphony-context-test.md",
		MiseTrustedConfigPaths: []string{"~/Workspace", "~/projects"},
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	want := "--setenv MISE_TRUSTED_CONFIG_PATHS /home/user/Workspace:/home/user/projects"
	if !strings.Contains(argStr, want) {
		t.Errorf("MISE_TRUSTED_CONFIG_PATHS missing or wrong, want %q in args:\n%s", want, argStr)
	}
}

func TestBuildBwrapArgs_MiseTrustedConfigPaths_Empty(t *testing.T) {
	cfg := WorkSandboxConfig{
		WorktreePath: "/home/user/repos/proj--issue1",
		Home:         "/home/user",
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if strings.Contains(argStr, "MISE_TRUSTED_CONFIG_PATHS") {
		t.Errorf("MISE_TRUSTED_CONFIG_PATHS should not appear when MiseTrustedConfigPaths is empty:\n%s", argStr)
	}
}

func TestExpandTildePaths(t *testing.T) {
	home := "/home/user"
	cases := []struct {
		input string
		want  string
	}{
		{"~/Workspace", "/home/user/Workspace"},
		{"~/projects/foo", "/home/user/projects/foo"},
		{"~", "/home/user"},
		{"/abs/path", "/abs/path"},
		{"relative/path", "relative/path"},
	}
	for _, tc := range cases {
		got := expandTildePaths([]string{tc.input}, home)
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("expandTildePaths(%q, %q) = %v, want %q", tc.input, home, got, tc.want)
		}
	}
}

func TestBuildBwrapArgs_SymlinkCandidatesBound(t *testing.T) {
	tmp := t.TempDir()

	container := filepath.Join(tmp, "myrepo")
	mainWT := filepath.Join(container, "main")
	nodeModules := filepath.Join(mainWT, "node_modules")
	if err := os.MkdirAll(nodeModules, 0o755); err != nil {
		t.Fatal(err)
	}

	featWT := filepath.Join(container, "myrepo--feat-1")
	if err := os.MkdirAll(featWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../main/node_modules", filepath.Join(featWT, "node_modules")); err != nil {
		t.Fatal(err)
	}

	wtJSON := `{"_config":{"symlink_candidates":["node_modules"]}}`
	if err := os.WriteFile(filepath.Join(container, ".worktrees.json"), []byte(wtJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := WorkSandboxConfig{
		WorktreePath: featWT,
		Home:         tmp,
		ContextFile:  "/tmp/symphony-context-test.md",
	}
	args := buildBwrapArgsForTest(t, cfg)
	argStr := strings.Join(args, " ")

	if !strings.Contains(argStr, "--bind "+nodeModules+" "+nodeModules) {
		t.Errorf("symlink target %q should be bound rw, got args:\n%s", nodeModules, argStr)
	}
}

func TestSelectSandboxGHToken_NilCfgFallsBackToInstallationToken(t *testing.T) {
	got := SelectSandboxGHToken(nil, "ghs_installation_token")
	if got != "ghs_installation_token" {
		t.Errorf("nil cfg must return the installation token; got %q", got)
	}
}

func TestSelectSandboxGHToken_EmptyPATFallsBackToInstallationToken(t *testing.T) {
	cfg := &config.Config{}
	got := SelectSandboxGHToken(cfg, "ghs_installation_token")
	if got != "ghs_installation_token" {
		t.Errorf("empty SandboxBotPAT must return the installation token; got %q", got)
	}
}

func TestSelectSandboxGHToken_NonEmptyPATWins(t *testing.T) {
	cfg := &config.Config{SandboxBotPAT: "github_pat_long_lived"}
	got := SelectSandboxGHToken(cfg, "ghs_installation_token")
	if got != "github_pat_long_lived" {
		t.Errorf("non-empty SandboxBotPAT must override the installation token; got %q", got)
	}
}

func TestSelectSandboxGHToken_NonEmptyPATWinsEvenWhenInstallationTokenEmpty(t *testing.T) {
	cfg := &config.Config{SandboxBotPAT: "github_pat_long_lived"}
	got := SelectSandboxGHToken(cfg, "")
	if got != "github_pat_long_lived" {
		t.Errorf("PAT override must apply regardless of installation-token freshness; got %q", got)
	}
}

// #419 regression: BuildWorkSandboxConfig must leave BinDir empty when the
// host has not yet been seeded with the #416 gh shim layout. bwrap aborts
// every spawn with `Can't find source path` if --ro-bind targets a missing
// dir, so the bot+pool path stayed broken until `make install-sandbox` ran.
// Gating BinDir on dirExists keeps mention dispatch online while the shim
// (and its metrics) silently degrades.
func TestBuildWorkSandboxConfig_BinDirOmittedWhenMissing(t *testing.T) {
	home := t.TempDir() // no .config/symphony/sandbox/bin under here
	cfg := BuildWorkSandboxConfig(WorkSandboxInputs{
		Home:         home,
		WorktreePath: filepath.Join(home, "wt"),
	})
	if cfg.BinDir != "" {
		t.Fatalf("BinDir must be empty when host bin/ is missing; got %q", cfg.BinDir)
	}
}

func TestBuildWorkSandboxConfig_BinDirSetWhenPresent(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".config", "symphony", "sandbox", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("seed bin dir: %v", err)
	}
	cfg := BuildWorkSandboxConfig(WorkSandboxInputs{
		Home:         home,
		WorktreePath: filepath.Join(home, "wt"),
	})
	if cfg.BinDir != binDir {
		t.Fatalf("BinDir must be set to %q when present; got %q", binDir, cfg.BinDir)
	}
}
