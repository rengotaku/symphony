package runner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"symphony/internal/config"
)

// ErrEventsLogPathRequired is returned by buildBwrapArgs when the caller did
// not supply WorkSandboxConfig.EventsLogPath. The sandbox refuses to launch
// rather than let log-event.sh fall back to `$PWD/.symphony-events.jsonl`,
// which would litter the worktree and trip ArchiveQAWorktrees' dirty check
// on the next impl tick (#201).
var ErrEventsLogPathRequired = errors.New("sandbox: EventsLogPath must be set (#201)")

// WorkSandboxConfig is the single data-driven sandbox spec used by both the
// coding flow (Runner.Run) and the bot flow (RunBot). Empty fields skip the
// corresponding --bind / --setenv arg — there is no enum or kind flag (#77).
type WorkSandboxConfig struct {
	WorktreePath string
	ProxyEnvVars []string // from proxy.Manager.EnvVars()
	// HeadroomBaseURL, when non-empty, is emitted as
	// `--setenv ANTHROPIC_BASE_URL <url>` so the sandbox claude routes its
	// model calls through the opt-in headroom compression proxy (#629).
	// Empty → no setenv → claude reaches api.anthropic.com directly (current
	// behavior). loopback is NO_PROXY-exempt (#625 DL#3) so this traffic
	// bypasses tinyproxy; the URL MUST carry the http:// scheme or claude
	// exits silently (PoC).
	HeadroomBaseURL string
	// SandboxGHToken is set as GH_TOKEN inside the sandbox so `gh` /
	// `git` use the App's installation token rather than picking up the
	// host's credentials. Always sourced from
	// InstallationTokenWithMinTTL(10m) at the call site (#76); the field
	// itself just propagates the resulting string.
	SandboxGHToken         string
	Home                   string   // host home dir ($HOME)
	CacheDirs              []string // $HOME-relative paths; nil/empty = defaultCacheDirs
	RoBinds                []string // $HOME-relative paths to ro-bind; symlinks resolved automatically
	MiseTrustedConfigPaths []string // ~ prefixed paths; passed as MISE_TRUSTED_CONFIG_PATHS env var
	ContextFile            string   // host path of issue context file to ro-bind into sandbox /tmp
	EventsLogPath          string   // host path of events.jsonl; rw-bound so hook writes land directly
	StopAttemptsPath       string   // host path of stop-attempts counter; rw-bound for stop-ci-check hook
	StopMaxAttempts        int      // max retries before draft conversion (passed as SYMPHONY_STOP_MAX_ATTEMPTS)

	// ActionLogPath / NoActionFlagPath wire the #50 salvage detection hooks
	// into the sandbox. record-action.sh (PostToolUse matcher=Bash) appends
	// one JSON line per GitHub/git write action to ActionLogPath;
	// check-action-recorded.sh (Stop) inspects that log and writes "1\n" to
	// NoActionFlagPath when no action was recorded. Both files are rw-bound
	// at the host path so the dispatcher can read the post-run state after
	// claude exits without an extra extract step. Coding flow leaves both
	// empty (no salvage detection); bot flow sets both.
	ActionLogPath    string
	NoActionFlagPath string

	// ClaudeProjectsDir is the host-side directory that holds Claude's
	// per-cwd session JSONL files (~/.claude/projects/<cwd-hash>/). When
	// non-empty it is rw-bound into the sandbox so `claude -p
	// --session-id <uuid>` / `--resume <uuid>` can read & append the
	// thread's transcript across runs (DL #7, DL13: only this specific
	// path, never the parent ~/.claude/projects/ as a whole).
	ClaudeProjectsDir string

	// RulesDir is the host path of the repo-versioned rules directory
	// (`<repoSandboxDir>/rules/`). When non-empty it is ro-bound onto
	// ~/.claude/rules/ so the sandbox claude reads the same rule set as
	// the host (modulo sandbox-specific deletions like Context Compaction
	// Recovery and tdd-guide agent references). Repo-versioned rather
	// than live-bind so `git diff` of symphony captures every behavior
	// change.
	RulesDir string

	// SkillCacheDir is the host path of the materialized skill cache
	// (`<cacheDir>/skills/`, populated by skillcache.Sync at daemon
	// startup). When non-empty it is ro-bound onto ~/.claude/skills/ so
	// the sandbox claude can invoke the allowlisted skills. The cache —
	// not ~/.claude/skills/ directly — is bound so live edits to host
	// skills don't silently affect bot runs.
	SkillCacheDir string

	// BinDir is the host path of <sandboxBaseDir>/bin/. It contains the
	// `gh` PATH shim (#416) and any future PATH-injected helpers. When
	// non-empty it is ro-bound at ~/.symphony/bin/ inside the sandbox
	// and prepended to PATH so every `gh` invocation — including ones
	// issued via `bash -c "..."` non-interactive subshells that bypass
	// ~/.zshrc — is intercepted by the shim and written to
	// SYMPHONY_ACTION_LOG. Empty skips the bind and PATH prepend
	// (legacy / unit-test path; the shim is not present).
	BinDir string

	// GitAuthorName / GitAuthorEmail are emitted as GIT_AUTHOR_NAME /
	// GIT_AUTHOR_EMAIL (and the matching GIT_COMMITTER_* pair) so commits
	// made inside the sandbox carry the configured identity regardless of
	// whatever git config the worktree inherits. The bot path (#59) sets
	// both to the GitHub App's bot identity so commits align with the
	// App's [bot] user. Both empty → no env vars emitted (coding flow
	// keeps its existing git-config-based identity).
	GitAuthorName  string
	GitAuthorEmail string

	// ClaudeMdPath is the host path of the CLAUDE.md to ro-bind onto
	// ~/.claude/CLAUDE.md. Both the coding flow and the bot flow point
	// this at `<repoSandboxDir>/CLAUDE.md` — the unified instruction
	// file. Required (non-empty): buildBwrapArgs always emits this bind,
	// and a missing file makes bwrap abort with a clear "no such file"
	// error rather than silently running with no instructions.
	ClaudeMdPath string

	// ContextDocsDir is the host path of the per-parent-issue context
	// document directory (~/.symphony/context/<owner>/<repo>/<parent>/).
	// When non-empty it is ro-bound at the same path inside the sandbox
	// so claude can read `_index.md` and the per sub-issue files without
	// re-fetching the GitHub API on every run (#261). Empty skips the
	// bind, preserving the current inline-injection behavior for callers
	// that don't yet plumb the directory through.
	ContextDocsDir string

	// MainWorktreePath is the host path of the shared read-only main worktree
	// (`<workspaceDir>/<repo>/main`). When non-empty it is ro-bound at the
	// same absolute path inside the sandbox so Claude can read the latest
	// origin/main without write access (#651). When empty the path is derived
	// from WorktreePath (parent dir + "main") if WorktreePath is set and the
	// derived dir exists.
	MainWorktreePath string
}

// BuildBwrapArgs is the exported wrapper around buildBwrapArgs. The bot pool
// spawner (#231) builds its own exec.Cmd outside this package and needs the
// same sandbox arg construction as RunBot — exposing the helper avoids
// duplicating ~200 lines of mount layout that must never drift between the
// pool path and the on-demand fallback. Internal callers continue to use
// buildBwrapArgs directly.
func BuildBwrapArgs(cfg WorkSandboxConfig) ([]string, error) {
	return buildBwrapArgs(cfg)
}

// buildBwrapArgs returns the argument list for `bwrap` (excluding the trailing `--` and actual command).
// The sandbox has:
//   - /usr ro-bind from host (covers binaries, libraries)
//   - /bin /lib /lib64 /sbin as symlinks into /usr
//   - /proc /dev /tmp (tmpfs)
//   - SSL certs and resolv.conf for HTTPS/DNS
//   - ~/.local ro-bind so the `claude` binary and mise shims/runtimes are accessible
//   - ~/.claude/.credentials.json ro-bind for Claude Code OAuth (DL13: only credentials, not bulk-bind)
//   - cfg.ClaudeMdPath ro-bind → ~/.claude/CLAUDE.md (unified instructions; both flows use <sandbox>/CLAUDE.md)
//   - ~/.config/symphony/sandbox/settings.json ro-bind → ~/.claude/settings.json (hooks definitions)
//   - ~/.config/symphony/sandbox/hooks ro-bind → ~/.claude/hooks (hook scripts referenced by settings.json)
//   - EventsLogPath rw-bind (pre-created empty file; hook writes land directly in logs/)
//   - ContextFile ro-bind onto sandbox /tmp (overlays fresh tmpfs so Claude can read issue context)
//   - worktreePath rw-bind
//   - language caches rw-bind (only dirs that actually exist on host)
//   - symlink_candidates targets rw-bind (resolved from .worktrees.json)
//   - ~/.ssh / ~/.config/symphony (directory itself) intentionally NOT bound (DL13)
//
// Mount order matters: `--tmpfs /tmp` must precede the `--ro-bind ContextFile ContextFile`
// that overlays the host context file path on top, otherwise the tmpfs would shadow the bind.
func buildBwrapArgs(cfg WorkSandboxConfig) ([]string, error) {
	// #201: EventsLogPath is mandatory across all claude spawn paths.
	// log-event.sh falls back to `$PWD/.symphony-events.jsonl` when
	// SYMPHONY_EVENT_LOG is unset, which silently pollutes the worktree
	// and trips ArchiveQAWorktrees' dirty check on the next impl tick.
	// Fail-fast here so a forgotten EventsLogPath on a new claude spawn
	// path can never silently regress this contract.
	if cfg.EventsLogPath == "" {
		return nil, ErrEventsLogPathRequired
	}
	args := []string{
		"--unshare-all",
		"--share-net", // network allowed; tinyproxy allow-list enforces FQDN restriction (DL12)

		// Core OS (ro)
		"--ro-bind", "/usr", "/usr",
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64",
		"--symlink", "usr/sbin", "/sbin",

		// Pseudo-filesystems
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",

		// SSL certs and DNS (ro)
		"--ro-bind", "/etc/ssl", "/etc/ssl",
		"--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf",
		"--ro-bind-try", "/etc/passwd", "/etc/passwd",
		"--ro-bind-try", "/etc/group", "/etc/group",

		// claude binary via ~/.local (ro)
		"--ro-bind", filepath.Join(cfg.Home, ".local"), filepath.Join(cfg.Home, ".local"),

		// Worktree (rw)
		"--bind", cfg.WorktreePath, cfg.WorktreePath,
	}

	// Resolve and bind the gitdir and commondir so git works from the worktree.
	// Worktree gitdir: the worktree's .git file points to a gitdir inside the
	// main repo's .git/worktrees/<name>. Without binding it (and the commondir
	// that points at the main .git), every git command inside the sandbox dies
	// with "fatal: not a git repository".
	// Security: both paths must reside under the container directory (sibling of
	// the worktree), preventing a crafted .git file from exposing /etc or ~/.ssh.
	// rw-bind (not ro-bind) is required: git commit/push writes lock files and object refs
	// to both the gitdir (.git/worktrees/<name>) and the commondir (main .git/).
	container := filepath.Dir(cfg.WorktreePath)
	if gitdir := readGitdirFromWorktree(cfg.WorktreePath); gitdir != "" && isWithinDir(gitdir, container) {
		args = append(args, "--bind", gitdir, gitdir)
		if common := readCommondir(gitdir); common != "" && isWithinDir(common, container) {
			args = append(args, "--bind", common, common)
		}
	}

	args = append(args,

		// Minimal home dir inside sandbox; create empty ~/.claude dir first,
		// then mount only the OAuth credentials file and sandbox-specific config (DL13: no bulk-bind)
		"--dir", cfg.Home,
		"--dir", filepath.Join(cfg.Home, ".claude"),
		"--ro-bind-try",
		filepath.Join(cfg.Home, ".claude", ".credentials.json"),
		filepath.Join(cfg.Home, ".claude", ".credentials.json"),

		// sandbox 専用 CLAUDE.md / settings.json を ~/.claude/ にバインド (DL13: specific files only)
		// ~/.config/symphony/sandbox/ はホスト側の固定パスで、インストール時にコピーされる
		// --ro-bind（-try でない）: ファイルが存在しない場合は bwrap がエラー終了する（意図的）
		// ClaudeMdPath は呼び出し側が必ず指定する: 統合された <sandbox>/CLAUDE.md を指す。
		"--ro-bind",
		cfg.ClaudeMdPath,
		filepath.Join(cfg.Home, ".claude", "CLAUDE.md"),
		"--ro-bind",
		filepath.Join(cfg.Home, ".config", "symphony", "sandbox", "settings.json"),
		filepath.Join(cfg.Home, ".claude", "settings.json"),
		// hook scripts (settings.json の hook command が参照する ~/.claude/hooks/log-event.sh)
		"--ro-bind",
		filepath.Join(cfg.Home, ".config", "symphony", "sandbox", "hooks"),
		filepath.Join(cfg.Home, ".claude", "hooks"),
	)

	// Rules dir: repo-versioned <repoSandboxDir>/rules/ → ~/.claude/rules/
	// so sandbox claude reads the same coding-style / git-workflow / security
	// rules as the host (sandbox fork omits Context Compaction Recovery and
	// tdd-guide references). Repo-versioned, not live-bound: edits to
	// ~/.claude/rules/ on the host are invisible until the operator updates
	// sandbox/rules/ in the symphony repo.
	if cfg.RulesDir != "" {
		args = append(args, "--ro-bind",
			cfg.RulesDir,
			filepath.Join(cfg.Home, ".claude", "rules"),
		)
	}

	// Skill cache: <cacheDir>/skills/ → ~/.claude/skills/
	// Populated by skillcache.Sync at daemon startup from the allowlist.
	// We bind the cache (not ~/.claude/skills/ on the host) so live host
	// edits don't silently flow into bot runs — reproducibility matches
	// repo state, not host state.
	if cfg.SkillCacheDir != "" {
		args = append(args, "--ro-bind",
			cfg.SkillCacheDir,
			filepath.Join(cfg.Home, ".claude", "skills"),
		)
	}

	// gh PATH shim dir (#416): <sandboxBaseDir>/bin/ → ~/.symphony/bin/
	// (ro-bind). The PATH prepend happens in the --setenv PATH below so
	// every `gh` call lands on the shim before the system `gh`.
	if cfg.BinDir != "" {
		args = append(args, "--ro-bind",
			cfg.BinDir,
			filepath.Join(cfg.Home, ".symphony", "bin"),
		)
	}

	// Claude session JSONL store (#19, DL #7). The host directory is
	// pre-created by the bot dispatch path (chmod 700) and rw-bound here
	// so `claude -p --session-id <uuid>` can write the transcript and
	// `--resume <uuid>` can read it back on subsequent mentions.
	// DL13: bind ONLY the specific cwd-hash subdir, never the parent
	// ~/.claude/projects/ tree.
	if cfg.ClaudeProjectsDir != "" {
		args = append(args, "--bind", cfg.ClaudeProjectsDir, cfg.ClaudeProjectsDir)
	}

	// EventsLogPath: hook script が JSON Lines を追記するファイル。
	// runner.go が run 開始前に空ファイルを作成し rw-bind することで、
	// sandbox 内からホスト側の logs/ に直接書き込める（run 後のコピー不要）。
	// #201 で空文字は ErrEventsLogPathRequired として上で reject 済み。
	args = append(args,
		// Working directory
		"--chdir", cfg.WorktreePath,

		// Clear host env, then set only what sandbox needs
		"--clearenv",
		"--setenv", "HOME", cfg.Home,
		"--setenv", "PATH",
		buildSandboxPath(cfg.Home, cfg.BinDir != ""),
		"--setenv", "GH_TOKEN", cfg.SandboxGHToken,

		"--bind", cfg.EventsLogPath, cfg.EventsLogPath,
		"--setenv", "SYMPHONY_EVENT_LOG", cfg.EventsLogPath,
	)

	// StopAttemptsPath: stop-ci-check hook が CI リトライカウントを記録するファイル。
	// runner.go が run 開始前に "0" で初期化し rw-bind する。
	if cfg.StopAttemptsPath != "" {
		args = append(args,
			"--bind", cfg.StopAttemptsPath, cfg.StopAttemptsPath,
			"--setenv", "SYMPHONY_STOP_ATTEMPTS_FILE", cfg.StopAttemptsPath,
		)
	}

	// StopMaxAttempts: stop-ci-check hook が draft 化に転換するまでの上限回数。
	if cfg.StopMaxAttempts > 0 {
		args = append(args,
			"--setenv", "SYMPHONY_STOP_MAX_ATTEMPTS", strconv.Itoa(cfg.StopMaxAttempts),
		)
	}

	// ActionLogPath: bot 経路のみ。record-action.sh が GitHub/git の書き込み
	// 系コマンドを 1 行 JSON で追記する。事前に空ファイルが用意されている前提で
	// rw-bind するため、bind 自体が存在しないファイル参照で失敗することはない。
	if cfg.ActionLogPath != "" {
		args = append(args,
			"--bind", cfg.ActionLogPath, cfg.ActionLogPath,
			"--setenv", "SYMPHONY_ACTION_LOG", cfg.ActionLogPath,
		)
	}

	// NoActionFlagPath: bot 経路のみ。check-action-recorded.sh が「アクション
	// なし」のときだけ "1\n" を書き込む。dispatcher は run 後にこのファイルを
	// 読んで salvage retry / fallback を判定する。
	if cfg.NoActionFlagPath != "" {
		args = append(args,
			"--bind", cfg.NoActionFlagPath, cfg.NoActionFlagPath,
			"--setenv", "SYMPHONY_NO_ACTION_FLAG", cfg.NoActionFlagPath,
		)
	}

	// Git identity env vars (#59). When the bot is operating as the GitHub
	// App's [bot] user we set both AUTHOR and COMMITTER explicitly so a
	// stray `git config user.email` inside the worktree does not silently
	// re-attribute commits to a human operator. Coding flow leaves these
	// empty and inherits identity from the worktree's git config.
	if cfg.GitAuthorName != "" {
		args = append(args,
			"--setenv", "GIT_AUTHOR_NAME", cfg.GitAuthorName,
			"--setenv", "GIT_COMMITTER_NAME", cfg.GitAuthorName,
		)
	}
	if cfg.GitAuthorEmail != "" {
		args = append(args,
			"--setenv", "GIT_AUTHOR_EMAIL", cfg.GitAuthorEmail,
			"--setenv", "GIT_COMMITTER_EMAIL", cfg.GitAuthorEmail,
		)
	}

	// MISE_TRUSTED_CONFIG_PATHS: symlinked mise config.toml が sandbox 内で壊れ symlink になる問題を
	// env var で回避する。~ は sandbox と同じ $HOME に展開される。
	if len(cfg.MiseTrustedConfigPaths) > 0 {
		expanded := expandTildePaths(cfg.MiseTrustedConfigPaths, cfg.Home)
		args = append(args,
			"--setenv", "MISE_TRUSTED_CONFIG_PATHS", strings.Join(expanded, ":"),
		)
	}

	// Context file: bind from host /tmp into sandbox (overlays the fresh tmpfs so Claude can read it)
	// ContextFile は必須。空文字の場合は runner.go の事前バリデーションで abort 済み
	args = append(args, "--ro-bind", cfg.ContextFile, cfg.ContextFile)

	// Context docs directory: ~/.symphony/context/<owner>/<repo>/<parent>/ → same path inside sandbox.
	// ro-bind (not rw) — Claude reads context docs but does not write them
	// directly during a clarify / mention run. Updates go through a separate
	// Claude run with rw access (future work).
	if cfg.ContextDocsDir != "" {
		args = append(args, "--ro-bind", cfg.ContextDocsDir, cfg.ContextDocsDir)
	}

	// Shared main worktree (#651): ro-bind so Claude can read the latest
	// origin/main without risk of corrupting the shared tree. Guest path is
	// identical to the host path so `../main/` relative navigation from the
	// feat worktree cwd works transparently. When MainWorktreePath is empty it
	// is derived from WorktreePath (container dir + "main"); the bind is
	// skipped when the directory does not exist on the host.
	mainPath := cfg.MainWorktreePath
	if mainPath == "" && cfg.WorktreePath != "" {
		mainPath = filepath.Join(filepath.Dir(cfg.WorktreePath), "main")
	}
	if mainPath != "" {
		if fi, fiErr := os.Lstat(mainPath); fiErr == nil && fi.IsDir() {
			args = append(args, "--ro-bind", mainPath, mainPath)
		}
	}

	// Read-only binds from config (DL13: symlinks resolved to real paths)
	for _, rel := range cfg.RoBinds {
		hostPath := filepath.Join(cfg.Home, rel)
		guestPath := hostPath
		resolved, err := filepath.EvalSymlinks(hostPath)
		if err != nil {
			continue // path doesn't exist or symlink target missing — skip silently
		}
		args = append(args, "--ro-bind", resolved, guestPath)
	}

	// Language caches: only bind dirs that exist on the host (DL16)
	for _, rel := range cfg.CacheDirs {
		dir := filepath.Join(cfg.Home, rel)
		if dirExists(dir) {
			args = append(args, "--bind", dir, dir)
		}
	}

	// symlink_candidates: bind symlink targets rw so npm install etc. work inside sandbox
	for _, target := range resolveSymlinkTargets(cfg.WorktreePath) {
		args = append(args, "--bind", target, target)
	}

	// Proxy env vars (HTTPS_PROXY, HTTP_PROXY, NO_PROXY)
	for _, env := range cfg.ProxyEnvVars {
		k, v, ok := strings.Cut(env, "=")
		if ok {
			args = append(args, "--setenv", k, v)
		}
	}

	// #629: route claude's model calls through the opt-in headroom proxy.
	// Empty → no setenv → identical bwrap args to a build without headroom.
	// The caller is responsible for gating this on headroom.enabled &&
	// Manager.Healthy() so an unhealthy proxy falls back to a direct
	// (NO_PROXY-exempt) connection instead of breaking the run.
	if cfg.HeadroomBaseURL != "" {
		args = append(args, "--setenv", "ANTHROPIC_BASE_URL", cfg.HeadroomBaseURL)
	}

	return args, nil
}

// resolveSymlinkTargets reads symlink_candidates from .worktrees.json in the container
// directory and returns the absolute paths that each symlink in the worktree points to.
//
// Defense-in-depth: targets must reside under the worktree's container directory
// (i.e., siblings of the worktree). This is the typical layout for shared resources
// like node_modules cache, and prevents a tampered .worktrees.json from binding
// sensitive host paths (e.g., /etc, ~/.ssh) into the sandbox rw.
func resolveSymlinkTargets(worktreePath string) []string {
	if worktreePath == "" {
		return nil
	}
	container := filepath.Dir(worktreePath)
	candidates := loadSymlinkCandidates(container)

	containerPrefix := container + string(filepath.Separator)

	var targets []string
	for _, candidate := range candidates {
		link := filepath.Join(worktreePath, candidate)
		target, err := os.Readlink(link)
		if err != nil {
			continue // not a symlink or doesn't exist
		}
		abs := filepath.Clean(filepath.Join(filepath.Dir(link), target))
		if abs != container && !strings.HasPrefix(abs, containerPrefix) {
			continue // target escapes the container directory
		}
		if _, err := os.Stat(abs); err != nil {
			continue // target doesn't exist on host
		}
		targets = append(targets, abs)
	}
	return targets
}

// wtConfig is the minimal structure of .worktrees.json needed for sandbox setup.
type wtConfig struct {
	Config struct {
		SymlinkCandidates []string `json:"symlink_candidates"`
	} `json:"_config"`
}

func loadSymlinkCandidates(container string) []string {
	data, err := os.ReadFile(filepath.Join(container, ".worktrees.json"))
	if err != nil {
		return nil
	}
	var cfg wtConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	return cfg.Config.SymlinkCandidates
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// readGitdirFromWorktree returns the absolute gitdir path stored in the
// worktree's .git file ("gitdir: <path>"), or "" when absent or unreadable.
// Git worktrees use a plain-file .git (not a directory) that contains a single
// "gitdir: /abs/path/.git/worktrees/<name>" line.
func readGitdirFromWorktree(wt string) string {
	data, err := os.ReadFile(filepath.Join(wt, ".git"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir: ") {
		return ""
	}
	p := strings.TrimPrefix(line, "gitdir: ")
	if !filepath.IsAbs(p) {
		p = filepath.Clean(filepath.Join(wt, p))
	}
	return p
}

// readCommondir resolves <gitdir>/commondir to the main repo's .git directory.
// In a worktree, commondir contains "../.." (relative), pointing at the main .git.
func readCommondir(gitdir string) string {
	data, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return ""
	}
	rel := strings.TrimSpace(string(data))
	return filepath.Clean(filepath.Join(gitdir, rel))
}

// isWithinDir returns true when path equals dir or is a descendant of it.
func isWithinDir(path, dir string) bool {
	if path == dir {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

// claudeProjectsDirFor returns the absolute host path of Claude's per-cwd
// session directory for the given worktree, following Claude Code's
// convention of replacing each '/' AND each '.' in the cwd with '-' under
// ~/.claude/projects/. This is the path the sandbox rw-binds so
// `claude -p --resume <uuid>` can read the JSONL transcript across runs.
// Kept in lower-case (unexported) so the bot package's same-shape
// ClaudeProjectsDir helper remains the single public API.
//
// '.' replacement is required for ~/.symphony/... worktrees: see issue #114.
func claudeProjectsDirFor(home, worktreePath string) string {
	encoded := strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-")
	return filepath.Join(home, ".claude", "projects", encoded)
}

// HeadroomProvider reports the liveness and base URL of the opt-in headroom
// compression proxy (#629). It is satisfied by *internal/headroom.Manager;
// declared here as an interface so the runner/pool/bot paths depend only on
// the two methods they need and avoid an import on the headroom package.
type HeadroomProvider interface {
	// Healthy reports whether the proxy is currently serving (warm-up done).
	Healthy() bool
	// BaseURL is the http://host:port to inject as ANTHROPIC_BASE_URL.
	BaseURL() string
}

// HeadroomBaseURL resolves the gated ANTHROPIC_BASE_URL to inject: the
// provider's BaseURL when it is non-nil and healthy, otherwise "" (no
// injection → direct connection fallback). Callers MUST pass a nil interface
// — not a typed-nil *Manager — when headroom is disabled, so the nil check
// holds and Healthy() is never invoked on a nil receiver.
func HeadroomBaseURL(p HeadroomProvider) string {
	if p == nil || !p.Healthy() {
		return ""
	}
	return p.BaseURL()
}

// WorkSandboxInputs is the caller-side argument bundle for BuildWorkSandboxConfig.
// Empty fields propagate as empty WorkSandboxConfig fields → no --bind / --setenv
// emitted by buildBwrapArgs. #77: a single shared builder removes the prior
// runner.Run / RunBot duplication of sbCfg construction.
type WorkSandboxInputs struct {
	Cfg            *config.Config
	Home           string
	WorktreePath   string
	SandboxGHToken string
	ProxyEnvVars   []string
	// HeadroomBaseURL is the already-gated headroom proxy URL (#629). Callers
	// resolve it via HeadroomBaseURL(provider) so it is empty unless headroom
	// is enabled AND healthy; it propagates verbatim to WorkSandboxConfig.
	HeadroomBaseURL   string
	ContextFile       string
	ClaudeProjectsDir string
	EventsLogPath     string
	StopAttemptsPath  string
	ActionLogPath     string
	NoActionFlagPath  string
	GitAuthorName     string
	GitAuthorEmail    string
	// ContextDocsDir is the host path of the per-parent-issue context
	// docs directory. Empty skips the sandbox mount (#261).
	ContextDocsDir string

	// MainWorktreePath is the host path of the shared read-only main worktree
	// (`<workspaceDir>/<repo>/main`). Propagated verbatim to
	// WorkSandboxConfig.MainWorktreePath. When empty, buildBwrapArgs derives it
	// from WorktreePath if the derived directory exists (#651).
	MainWorktreePath string
}

// BuildWorkSandboxConfig assembles a WorkSandboxConfig from caller-side
// state plus the deployment-wide sandbox layout under
// <Home>/.config/symphony/sandbox{,-cache}. Both runner.Run (coding) and
// RunBot (bot) call this so the two flows can never drift on mount layout.
//
// Cfg may be nil only in unit tests that exercise the helper itself;
// production callers always pass a real config.Config so CacheDirs /
// RoBinds / MiseTrustedConfigPaths land in the resulting struct.
func BuildWorkSandboxConfig(in WorkSandboxInputs) WorkSandboxConfig {
	sandboxBaseDir := filepath.Join(in.Home, ".config", "symphony", "sandbox")
	cfg := WorkSandboxConfig{
		WorktreePath:      in.WorktreePath,
		ProxyEnvVars:      in.ProxyEnvVars,
		HeadroomBaseURL:   in.HeadroomBaseURL,
		SandboxGHToken:    in.SandboxGHToken,
		Home:              in.Home,
		ContextFile:       in.ContextFile,
		EventsLogPath:     in.EventsLogPath,
		StopAttemptsPath:  in.StopAttemptsPath,
		ActionLogPath:     in.ActionLogPath,
		NoActionFlagPath:  in.NoActionFlagPath,
		ClaudeProjectsDir: in.ClaudeProjectsDir,
		RulesDir:          filepath.Join(sandboxBaseDir, "rules"),
		SkillCacheDir:     filepath.Join(in.Home, ".config", "symphony", "sandbox-cache", "skills"),
		BinDir:            filepath.Join(sandboxBaseDir, "bin"),
		ClaudeMdPath:      filepath.Join(sandboxBaseDir, "CLAUDE.md"),
		GitAuthorName:     in.GitAuthorName,
		GitAuthorEmail:    in.GitAuthorEmail,
		ContextDocsDir:    in.ContextDocsDir,
		MainWorktreePath:  in.MainWorktreePath,
	}
	if in.Cfg != nil {
		cfg.CacheDirs = in.Cfg.Sandbox().CacheDirs
		cfg.RoBinds = in.Cfg.Sandbox().RoBinds
		cfg.MiseTrustedConfigPaths = in.Cfg.Sandbox().MiseTrustedConfigPaths
		cfg.StopMaxAttempts = in.Cfg.Runner().StopMaxAttempts
	}
	return cfg
}

// SelectSandboxGHToken returns the token to inject as the sandbox `GH_TOKEN`.
// When cfg.GetString("bot.sandbox_pat") is set (#264), the long-lived Fine-grained PAT wins
// — the installation token's ~1h TTL was getting consumed by long PR Ops
// claude runs and the trailing `git push` / `gh api` calls were returning
// 401. Empty PAT falls back to the installation token (legacy #76 path).
// cfg may be nil; the function returns the installation token unchanged.
func SelectSandboxGHToken(cfg *config.Config, installationToken string) string {
	if cfg != nil && cfg.GetString("bot.sandbox_pat") != "" {
		return cfg.GetString("bot.sandbox_pat")
	}
	return installationToken
}

// buildSandboxPath constructs the PATH env var for the sandbox. When
// includeShim is true, the symphony bin dir (where the #416 gh shim lives)
// is prepended so it wins over /usr/bin/gh in resolution. The remaining
// entries match the legacy fixed order: mise shims → ~/.local/bin → system.
func buildSandboxPath(home string, includeShim bool) string {
	parts := []string{
		filepath.Join(home, ".local", "share", "mise", "shims"),
		filepath.Join(home, ".local", "bin"),
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	}
	if includeShim {
		parts = append([]string{filepath.Join(home, ".symphony", "bin")}, parts...)
	}
	return strings.Join(parts, ":")
}

// expandTildePaths replaces a leading "~/" or bare "~" with home in each path.
func expandTildePaths(paths []string, home string) []string {
	result := make([]string, len(paths))
	for i, p := range paths {
		switch {
		case strings.HasPrefix(p, "~/"):
			result[i] = filepath.Join(home, p[2:])
		case p == "~":
			result[i] = home
		default:
			result[i] = p
		}
	}
	return result
}
