# GitHub Bot — Mention Dispatch

This document describes the bot feature that responds to `@<bot>` mentions on
issues and pull requests. It is operationally independent from the symphony
coding daemon, but they share the same SQLite store and worktree workspace.

## Trigger

The bot polls Project v2 (#4) for items in selected statuses and reads new
comments on each item. A comment fires the bot when:

1. The item is a tracked Project v2 entry.
2. The item's **Status** is `Backlog` or `In Review`.
3. The first line of the comment is exactly `@<alias>` or
   `@<alias>:<model>` (alias matching is strict; aliases come from
   `SYMPHONY_BOT_MENTION_ALIASES`, default `symphony`).
4. The author is not the bot itself (bot-authored comments are filtered).
5. The author is on the **author allowlist** (#75 — see below). Anyone
   off the list is silently dropped before any rate-limit-consuming
   lookup runs.
6. No other mention is currently `Processing` for the same item (#29
   exclusive lock).

### Author allowlist (#75)

Anyone on GitHub can comment on a public issue, so without an allowlist
a third party can fire the bot — and any text they write feeds into a
prompt the bot then acts on. The allowlist closes that door:

| Setting | Type | Behaviour |
|---------|------|-----------|
| `SYMPHONY_BOT_ALLOWED_AUTHORS` (env) | CSV | List of GitHub logins permitted to mention the bot. Env wins over TOML. |
| `[bot] allowed_authors` (TOML) | array of strings | Same effect as the env var. |
| _unset (empty)_ | — | **Fail-secure default**: only the repo owner half of `owner/repo` may mention the bot. "Empty = wide open" is intentionally NOT supported. |

Comparison is case-insensitive (GitHub logins are case-insensitive — so
`Rengotaku` and `rengotaku` are the same person). Whitespace and a
leading `@` are stripped from each entry, so `["@alice", " bob "]`
behaves the same as `["alice", "bob"]`.

A mention from an off-list author is **silently dropped**: the bot does
not reply, does not post a warning, does not transition the Project
status. The off-list author sees only silence, so a probing third party
gets no signal that an allowlist exists or that they were rejected.
This is deliberate — feedback would just turn the bot into an oracle
for enumerating who is allowed.

The `[bot]` GitHub App identity does **not** need to be on the list —
the IsBot filter (login `[bot]` suffix or `User.Type == "Bot"`) runs
before the allowlist check, so the bot still cannot fire on its own
posts even if the allowlist is misconfigured.

### Model selection (#55)

The optional `:<model>` suffix picks which Claude model handles the run.
Only suffixes configured in `[bot.models]` are accepted — an unknown
suffix (e.g. `@symphony:opsu` typo) is silently rejected so the user
notices the silence and corrects it rather than paying for the wrong
model.

| Mention | Model used |
|---------|-----------|
| `@symphony` | `claude-sonnet-4-6` (default) |
| `@symphony:sonnet` | `claude-sonnet-4-6` |
| `@symphony:opus` | `claude-opus-4-7` |
| `@symphony:haiku` | not matched — bot stays silent |
| `@symphony:` | not matched — empty suffix is rejected |
| `@symphony:opus please look` | not matched — extra text after the suffix |

Operators can override or extend the alias → model map under `[bot.models]`
in `~/.config/symphony/config.toml`. Setting an alias to the empty string
removes it (the corresponding `@symphony:<alias>` mention will then be
rejected like any unknown suffix).

### Slash commands (#78)

The optional ` /<command>` suffix routes the mention to a dedicated
host-side handler instead of the Q&A pipeline. The trigger shape is
mutually exclusive with `:<model>` — pick one or the other:

| Mention | Effect |
|---------|--------|
| `@symphony /codereset` | Reset the thread's worktree to `origin/<base>` and `git clean -fdx`. |
| `@symphony /unknown` | not matched — bot stays silent |
| `@symphony /codereset please` | not matched — trailing text rejected |
| `@symphony/codereset` | not matched — separator must be a single space |

Unknown commands are **silently rejected** rather than falling back to
Q&A — the same rationale as the `:<model>` rule: a typo'd command
surfaces as silence so the author notices, instead of being misrouted
to a regular run.

The currently supported commands are:

| Command | What it does |
|---------|--------------|
| `/codereset` | Runs `git fetch origin <base>` + `git reset --hard origin/<base>` + `git clean -fdx` in the thread's worktree, then posts a success / failure comment. `<base>` is resolved dynamically from `origin/HEAD` so `master`-default repos work without configuration. Host-side `exec` only — no sandbox, no claude. No rate limit (誤爆しても再実行で復旧できるため). The author allowlist still applies (off-list invocations are silent-dropped). |

`/codereset` is best understood as "drop everything I told the bot to
do in this worktree": uncommitted edits the bot or the user staged
during a Q&A run vanish, and the worktree returns to the tip of its
upstream branch. Remote refs are untouched — no `git push`, no
`--force` (やってはいけないこと #2). If you need to recover the
discarded state, retrieve it from `git reflog` on the host.

### Surfaces (#37)

The bot listens on three GitHub comment surfaces. All three resolve back
to the same Project v2 item — the **parent Issue** — so the Processing
lock, worktree reuse, and per-thread caps stay keyed on the work item
regardless of where the user mentioned from.

| Surface | Source | State key | How resolved |
|---------|--------|-----------|--------------|
| Issue conversation | `/repos/{owner}/{repo}/issues/comments` | the Issue itself | direct |
| PR conversation tab | `/repos/{owner}/{repo}/issues/comments` (GitHub returns PR conversation comments here too) | the **parent Issue** | branch name `feat/issue-<N>-<hash>` first; `closingIssuesReferences` fallback |
| PR Files-changed (review-line) tab | `/repos/{owner}/{repo}/pulls/comments` | the **parent Issue** | same as PR conversation |

Replies land on the **source** surface: a review-line mention is answered
inside the same diff thread via
`/repos/{owner}/{repo}/pulls/{N}/comments/{review_comment_id}/replies`,
while conversation mentions go to `/issues/{N}/comments`. Cost-cap and
turn-cap warnings always go to the source surface so the user sees them
without leaving the tab they were on.

A PR mention whose parent Issue cannot be resolved (no symphony-style
branch name and no `Closes #N` reference) is **silently skipped** — the
bot only owns work that is tracked in the Project. A PR mention whose
parent Issue is resolved but **not** in Backlog/In Review is also
skipped: parking an item in `Done` or `Failed` opts out of bot
participation.

## Modes

The bot's operational mode is **derived from the Project v2 Status** of the
item carrying the mention. There is no manual mode override; users move the
item to the right column and mention.

| Mode        | Trigger Status | Capabilities (in addition to Q&A) |
|-------------|----------------|-----------------------------------|
| Issue Ops   | `Backlog`      | Edit issue body via `gh issue edit`. Create sub-issues via the GraphQL `addSubIssue` mutation. **Cannot** modify code, commit, or push. |
| PR Ops      | `In Review`    | Modify code in the worktree, `git commit`, `git push` to the PR branch, edit the PR body via `gh pr edit`. Since #37 the role also accepts Issue Ops on the **parent Issue** (edit title/body, create sub-issues, adjust labels) so a PR reviewer can keep the tracking issue in sync without leaving the PR thread. Every parent-Issue edit must be summarized as a comment on the PR thread. **Cannot** open / close / merge PRs, **cannot** close the parent Issue, **cannot** force-push. |
| Q&A         | both           | Read context (issue body, recent comments, files in the worktree) and reply with text. No state changes. Always available regardless of mode — the model decides whether the user is asking a question or requesting an operation. |

Any other Status (`Ready`, `In Progress`, `Done`, `Failed`, `Processing`) is
**not** a trigger — the poller does not even fetch comments for items in
those columns. The dispatcher additionally early-aborts if it ever receives
an event with an unsupported or empty Status (#30 やってはいけないこと #4):
defaulting to a mode would risk pushing PR Ops actions to a Backlog item or
vice versa.

## Worktree resolution

Each thread maps to one worktree on disk; the mapping depends on mode:

| Mode      | Worktree path                                         | How it is created               |
|-----------|-------------------------------------------------------|---------------------------------|
| Issue Ops | `<workspace>/<repo>/<repo>--bot-issue-<N>-<hash>`     | `wt tree add` on first mention. Branch is `bot/issue-<N>-<hash>` (deterministic hash of `owner/repo#N`), based off `main` HEAD. Re-used across mentions for the same thread until the cache is invalidated. |
| PR Ops    | `<workspace>/<repo>/<repo>--feat-issue-<N>-*`         | The worktree symphony already created for the PR. The bot does NOT spawn a parallel worktree for an in-flight PR (#19 やってはいけないこと #1). When several `feat-issue-<N>-*` worktrees exist (e.g. a stale closed PR's tree is still on disk), the most-recently-modified one wins. |

A status transition (`Backlog → In Review`) bypasses the cache: the next
mention re-resolves against the new mode's policy so PR Ops never lands on
the throwaway `bot/issue-N-*` branch.

## Concurrency

When the dispatcher accepts a mention it transitions the item's Status to
`Processing` (the option ID is set via `SYMPHONY_BOT_PROJECT_STATUS_PROCESSING`).
The poller's Status filter excludes `Processing`, so any further mention on
the same item naturally **waits one polling tick** until the run finishes
and Status is restored. There is no in-process mention queue — back-pressure
is the polling interval itself.

The Status restore runs even on panic / timeout (Go `defer` with
`context.Background`), so a stuck run cannot leave the item in `Processing`
permanently.

## Cost / turn caps

Each thread has a rolling 24-hour window with a per-thread turn cap
(`SYMPHONY_BOT_MAX_TURNS_PER_WINDOW`, default 20) and a token cap
(`SYMPHONY_BOT_TOKEN_CAP_INPUT` / `SYMPHONY_BOT_TOKEN_CAP_OUTPUT`). When
either is exceeded, the dispatcher posts a one-off warning and skips
further mentions on that thread until the window rolls over.

### Per-mode buckets (#60)

Counters accumulate independently per `(thread, mode)` bucket so a PR Ops
turn (which can consume an order of magnitude more input tokens than a
Q&A turn) does not drain the Issue Ops or Q&A budget on the same thread,
and vice-versa. Three buckets exist: `qa` (synthesized events / legacy
fallback), `issue_ops` (Backlog), and `pr_ops` (In Review). Rows are
stored in the `bot_quota` SQLite table keyed on `(thread_key, mode)`.
The schema is migrated idempotently — opening an existing metrics DB
issues `CREATE TABLE IF NOT EXISTS bot_quota`, and the legacy
`bot_threads` cap columns remain in place for back-compat (they are no
longer read at runtime).

Each bucket has its own one-shot warning flag, so a thread that has
exhausted its PR Ops turn budget still gets a fresh warning the first
time its Issue Ops bucket exceeds the cap.

### Per-mode overrides

The defaults are mode-agnostic. To tighten one mode without touching
the others, set the corresponding env var (`SYMPHONY_BOT_<MODE>_*`) or
the matching key under `[bot]` in `~/.config/symphony/config.toml`:

| Env / TOML | Effect |
|------------|--------|
| `SYMPHONY_BOT_QA_MAX_TURNS_PER_WINDOW` / `qa_max_turns_per_window` | Override `MaxTurns` for the `qa` bucket only |
| `SYMPHONY_BOT_QA_TOKEN_CAP_INPUT` / `qa_token_cap_input` | Override input-token cap for `qa` only |
| `SYMPHONY_BOT_QA_TOKEN_CAP_OUTPUT` / `qa_token_cap_output` | Override output-token cap for `qa` only |
| `SYMPHONY_BOT_ISSUE_OPS_MAX_TURNS_PER_WINDOW` / `issue_ops_max_turns_per_window` | Override turn cap for `issue_ops` only |
| `SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_INPUT` / `issue_ops_token_cap_input` | Override input-token cap for `issue_ops` only |
| `SYMPHONY_BOT_ISSUE_OPS_TOKEN_CAP_OUTPUT` / `issue_ops_token_cap_output` | Override output-token cap for `issue_ops` only |
| `SYMPHONY_BOT_PR_OPS_MAX_TURNS_PER_WINDOW` / `pr_ops_max_turns_per_window` | Override turn cap for `pr_ops` only |
| `SYMPHONY_BOT_PR_OPS_TOKEN_CAP_INPUT` / `pr_ops_token_cap_input` | Override input-token cap for `pr_ops` only |
| `SYMPHONY_BOT_PR_OPS_TOKEN_CAP_OUTPUT` / `pr_ops_token_cap_output` | Override output-token cap for `pr_ops` only |

Any per-mode value left unset (zero) falls back to the existing
mode-agnostic cap (`SYMPHONY_BOT_MAX_TURNS_PER_WINDOW` /
`SYMPHONY_BOT_TOKEN_CAP_INPUT` / `SYMPHONY_BOT_TOKEN_CAP_OUTPUT`), so an
operator who has only configured the base knobs keeps the pre-#60
behaviour. Cooldown (`SYMPHONY_BOT_COOLDOWN`) and rolling-window width
(`SYMPHONY_BOT_TURN_WINDOW`) stay shared across modes — they are
properties of the thread, not of the operational mode.

## Credential model

The bot's sandbox `GH_TOKEN` is a freshly-minted GitHub App installation
token (~1h TTL) for **every mode** (#76). The pre-#76 split where Q&A
used a separate read-only Fine-grained PAT (`SYMPHONY_SANDBOX_BOT_PAT`)
is gone — that env var is no longer read by anything, and the matching
`SandboxBotPAT` config field has been removed.

- **All modes** (`qa` / `issue_ops` / `pr_ops`) — the same App
  installation token is forwarded into the sandbox's `GH_TOKEN`. `gh`,
  `git push`, and the GraphQL clients all run as the App's `[bot]`
  identity.
- **Issue Ops / PR Ops only** — `GIT_AUTHOR_*` / `GIT_COMMITTER_*` are
  also pre-populated from `SYMPHONY_BOT_NAME` so commits do not inherit
  the worktree's git config identity. Q&A keeps these unset because it
  is not expected to commit.

Read-only defense for Q&A no longer leans on a second PAT. The author
allowlist (#75) is the gate: only mentions from configured maintainers
are dispatched at all, so a third-party prompt-injection attempt cannot
even reach the sandbox. `runner.RunBot` enforces a single rule across
all modes: the installation token must be present.

The mint hook is `bot.NewInstallationTokenSource(*http.Client,
config.GithubAppConfig)`. The daemon builds it once at startup and
shares it between the coding flow (`runner.NewRunner`) and the bot
flow (`BotRunner.WithTokenSource`); a misconfigured GitHub App is a
hard startup error.

To stop a near-expiry token from racing a long sandbox command, both
flows mint via `InstallationTokenWithMinTTL(ctx, 10*time.Minute)`. When
the cached transport's token has under 10 minutes of TTL the wrapper
spins up a NEW transport (cache held by other callers is not perturbed)
and force-mints a fresh ~1h token. The 10-minute floor is a #76 spec
constant — keep `botInstallTokenMinTTL` (`internal/bot/runner.go`) and
`codingInstallTokenMinTTL` (`internal/runner/runner.go`) in sync.

The installation token is **never persisted** (no SQLite row, no on-disk
cache). Runs that outlive the freshly-minted token's TTL rely on the
snapshot at sandbox launch — the 10-minute floor is the only freshness
guarantee, no mid-run refresh.

> **#30 follow-up:** PR Ops also needs the streaming watchdog from the
> coding runner (`internal/runner/claude.go`) to tolerate long Edit/Bash
> loops without the current bot runner's 5-minute timeout. The mode
> dispatch foundation lives in this PR; the runner switch is a follow-up.

## Salvage on silent runs (#50)

Some Q&A turns end without claude producing any visible action — no
comment, no commit, no `gh pr edit`, and an empty stdout reply. Pre-#50
this surfaced as either silence on the GitHub thread or a generic
"応答生成に失敗しました" fallback that did not distinguish "claude
crashed" from "claude decided it had nothing to do". The salvage path
adds a 3-stage flow so the user always sees a meaningful reply:

1. **Detect.** The sandbox runs two hooks during each Q&A turn.
   - `record-action.sh` (PostToolUse, matcher `Bash`) inspects every
     successful Bash command and appends a one-line JSON record to
     `SYMPHONY_ACTION_LOG` when the command writes to GitHub or pushes
     to git: `gh issue comment`, `gh pr comment`, `gh pr create/edit
     --body[-file]`, `gh api .../comments -X POST`, `gh api .../pulls/...
     -X PATCH|PUT`, or `git push`. Failed Bash calls (exit_code != 0)
     are ignored because a 4xx response from GitHub does not change the
     thread state.
   - `check-action-recorded.sh` (Stop) reads `SYMPHONY_ACTION_LOG` after
     claude's final turn. When the file is empty it writes `1\n` to
     `SYMPHONY_NO_ACTION_FLAG`; otherwise it clears the flag. Both
     hooks exit 0 unconditionally so a hook bug cannot pin claude to
     a non-zero status. The flag is idempotent across multiple Stop
     firings (other Stop hooks may emit `decision:block` and trigger a
     re-Stop).
2. **Retry once.** The dispatcher reads the flag file after `claude -p`
   exits. When it is set AND the reply is empty, `runner.RunBot`
   returns `ErrBotRunNoAction`, which the dispatcher recognises with
   `errors.Is`. It then issues exactly one `claude -p --resume
   <session_id>` with a structured salvage prompt (see
   `internal/bot/prompt.go::BuildSalvageRetryPrompt`) that asks claude
   to commit to one of three outcomes:
   - **(1)** "already completed" — say nothing further.
   - **(2)** "tried and was blocked" — post a 1-line reason comment.
   - **(3)** "no further action needed" — post a 1-line acknowledgement.
   The retry inherits the same timeout / sandbox / hook set as the
   first turn. The retry counter is dispatcher-local: at most one
   retry per mention, never recursive.
3. **Fallback.** When the retry also fails (still no action recorded,
   or hard error), the dispatcher posts the generic
   "応答生成に失敗しました" comment so the user is never left silent.
   Hard errors (timeout, exec crash) on the first turn skip the retry
   entirely — there is no reason to think a second `--resume` would
   recover from them.

The two host-side state files (action log + flag) live under a
per-run dir at `<home>/.config/symphony/run-state/<thread>-<unix-nano>/`
and are removed via `defer os.RemoveAll` when the run returns. The
sandbox `--bind`s them at the same host paths so the hook scripts and
the dispatcher see one filesystem view.

## Observability

Each turn appends one structured log line at level INFO with `mode`,
`thread`, `comment_id`, `session`, `resume`, `exit_code`, `input_tokens`,
`output_tokens`. The full sandbox transcript (stream-json + stderr) is
written to `~/.config/symphony/logs/bot/<thread>-<unix-ts>.log` so a single
thread is easy to grep across mentions.

### Active Runs in the web UI (#74)

A live bot turn appears in `/runs/live` next to coding flow runs, tagged
with a `bot` kind badge so the two are visually distinct. When
`runner.RunBot` boots the per-run `tinyproxy`, `internal/proxy.Manager`
also writes a sidecar `~/.config/symphony/run/<stem>.run.json` carrying
`{kind: "bot", log_path: ".../logs/bot/<stem>.log"}`. `scanActiveRuns`
reads the sidecar and joins it back to the actual log path, which is
why the bot subdirectory does not break Active Runs the way it would
under the legacy `<LogsDir>/<run_id>.log` convention. Clicking a bot row
opens `/runs/live/<run_id>` and streams the same transcript via SSE.

## Egress proxy (#79)

Every bot run starts a per-run `tinyproxy` on a 127.0.0.1 ephemeral port
and injects `HTTP_PROXY` / `HTTPS_PROXY` into the sandbox. Unlike the
coding flow's allow-list mode, the bot path runs with `AllowAll=true`:
the proxy forwards every `CONNECT` and writes an access log to
`~/.config/symphony/logs/bot/<thread>-<ts>-proxy.log`. The intent is to
collect real traffic from claude / curl / git before tightening the
allow-list — claude already breaks on a too-strict list (parent #73 DL),
so #79 ships logging first and the allow-list decision is deferred to a
follow-up.

Operationally:

- The proxy starts inside `runner.RunBot` and is stopped via `defer
  pm.Stop()` so a crashed turn cannot leak the child process.
- The log path is derived from the bot run log (`<thread>-<ts>.log` →
  `<thread>-<ts>-proxy.log`) so a single `ls` of the run state surfaces
  both files side-by-side.
- bot and coding paths now share the same `proxy.Manager` shape — the
  only difference is `Options.AllowAll` (bot=true, coding=false).

To inspect a captured log:

```
symphony proxy-stats ~/.config/symphony/logs/bot/<thread>-<ts>-proxy.log
```

The command prints the top N FQDNs by hit count plus the most recent
timestamp each domain was seen on. Only FQDNs are surfaced; paths and
query strings are dropped before any output to keep URL-embedded tokens
out of stdout. The `--format json` flag emits the same data as a JSON
array for piping into a longer-term aggregator.

## Out of scope (#30)

- A `@<bot> revert` command to roll back a misfired bot push. Tracked as a
  separate sub-issue under the parent #12.
- Manual mode override (e.g. `@<bot> --qa-only` to suppress operations).
- Comment compaction for long-running threads (#12 残スコープ).
- Direct PR creation from a Backlog thread (the symphony coding flow
  remains the only path Backlog → PR).
