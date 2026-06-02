> **俯瞰**: daemon 全体のサブプロセス構成は [`docs/2.1-subprocesses-overview.md`](2.1-subprocesses-overview.md) を参照してください。

# GitHub Bot — Mention Dispatch

> 俯瞰: [`docs/1.1-web-daemon-roles.md`](1.1-web-daemon-roles.md)

> クイックスタート（操作概要）: [`docs/bot-quickstart.md`](bot-quickstart.md)
> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

This document describes the bot feature that responds to `@<bot>` mentions on
issues and pull requests. It is operationally independent from the symphony
coding daemon, but they share the same SQLite store and worktree workspace.

## Trigger

The bot polls Project v2 (#4) for items in selected statuses and reads new
comments on each item. A comment fires the bot when:

1. The item is a tracked Project v2 entry.
2. The item's **Status** is `Backlog` or `In Review`.
3. The first line of the comment matches the unified mention grammar
   `@<alias>[:<model>][ /<command> [args]]` (alias matching is strict;
   aliases come from `SYMPHONY_BOT_MENTION_ALIASES`, default `symphony`).
   See [`docs/bot-mentions.md`](bot-mentions.md) for the full grammar.
4. The author is not the bot itself (bot-authored comments are filtered).
5. The author is on the **author allowlist** (#75 — see below). Anyone
   off the list is silently dropped before any rate-limit-consuming
   lookup runs.
6. No other mention is currently being processed for the same item by
   the daemon (in-process mutex guard, #93).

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

The `:<model>` suffix is **orthogonal** to the `/<command>` suffix: both,
either, or neither may appear in a single mention. See
[`docs/bot-mentions.md`](bot-mentions.md) for the full grammar and examples.

| Mention | Model used |
|---------|-----------|
| `@symphony` | `claude-sonnet-4-6` (default) |
| `@symphony:sonnet` | `claude-sonnet-4-6` |
| `@symphony:opus` | `claude-opus-4-7` |
| `@symphony:opus /retry` | `claude-opus-4-7` for the retry command |
| `@symphony:haiku` | not matched — bot stays silent |
| `@symphony:` | not matched — empty suffix is rejected |

Operators can override or extend the alias → model map under `[bot.models]`
in `~/.config/symphony/config.toml`. Setting an alias to the empty string
removes it (the corresponding `@symphony:<alias>` mention will then be
rejected like any unknown suffix).

### Retry commands (#119, updated #195)

Mentions on **Failed** items accept a `/retry` slash command. The model
alias is optional — `/retry` works with or without `:<model>`:

| Mention | Effect |
|---------|--------|
| `@symphony /retry` | Request retry with default model — accepted for `auto` and `mention` class failure causes. |
| `@symphony:opus /retry` | Request retry with opus model. |
| `@symphony:opus retry` | **Legacy form** (no slash) — unmatched; bot may post a one-time hint. |
| `@symphony retry` | **Not matched** — missing `/` prefix. |

On rejection the bot adds a 😕 reaction to the mention comment (same signal
as the short-burst cooldown). On acceptance it adds 👀 and flips the item
status **Failed → Ready** so the flow runner picks it up on the next poll.

For `infra` class failures (e.g. `runtime_error`, `oauth_refresh`) `/retry` is
rejected with 😕. Fix the underlying cause first, then move the item status to
**Ready** manually.

#### Cause × command policy

| Failure cause | `retry` |
|---------------|---------|
| `heartbeat_killed`, `rate_limit_exceeded`, `context_fetch` (auto) | ✅ |
| `timeout`, `no_pr_created`, `worktree`, `worktree_ensure_clone` (mention) | ✅ |
| `runtime_error`, `prompt_render`, `oauth_refresh`, `install_token`, `proxy`, `setup_log_dir` (infra) | 😕 — 手動で Ready に変更 |
| unknown cause | 😕 (treated as infra) — 手動で Ready に変更 |

#### Cooldown and quota

Retry mentions share the `qa` throttle bucket with regular Q&A mentions. A
successful retry records a turn in that bucket so a rapid second retry within
the 60 s cooldown window is silently dropped with 😕. The per-item attempt cap
and sliding-window cap from #117 are also applied.

### Slash commands (#78, updated #195)

The optional ` /<command> [args]` suffix routes the mention to a dedicated
host-side handler instead of the Q&A pipeline. Since #195 the `/<command>`
suffix is **orthogonal** to `:<model>` — both may appear in the same mention:

| Mention | Effect |
|---------|--------|
| `@symphony /codereset` | Reset worktree to `origin/<base>` and `git clean -fdx`. |
| `@symphony:opus /codereset` | Same, with opus model for any associated Q&A context. |
| `@symphony /codereset some-arg` | `/codereset` with positional arg `some-arg` (passed as `SlashArgs`). |
| `@symphony /unknown` | not matched — bot stays silent |
| `@symphony/codereset` | not matched — separator must be a single space |

Unknown commands are **silently rejected** rather than falling back to
Q&A — a typo'd command surfaces as silence so the author notices and
corrects it. Arguments are space-separated tokens with **no `--` prefix**
(e.g. `/codereset reset-hard`, not `/codereset --reset-hard`). See
[`docs/bot-mentions.md`](bot-mentions.md) for the full grammar.

The currently supported commands are:

| Command | What it does |
|---------|--------------|
| `/codereset` | Runs `git fetch origin <base>` + `git reset --hard origin/<base>` + `git clean -fdx` in the thread's worktree, then posts a success / failure comment. `<base>` is resolved dynamically from `origin/HEAD` so `master`-default repos work without configuration. Host-side `exec` only — no sandbox, no claude. No rate limit (誤爆しても再実行で復旧できるため). The author allowlist still applies (off-list invocations are silent-dropped). |
| `/clarify` | Runs the spec-review Claude pass for the thread's issue (formerly the Status-triggered First thing flow, #410). Status-independent — works from Backlog / Discussion / etc. Always uses opus and records metrics under `issue_kind = "clarify"` so the Q&A turn quota is unaffected. Never flips Project Status. See [`/clarify` 仕様レビュー](#clarify-仕様レビュー-410) below. |

`/codereset` is best understood as "drop everything I told the bot to
do in this worktree": uncommitted edits the bot or the user staged
during a Q&A run vanish, and the worktree returns to the tip of its
upstream branch. Remote refs are untouched — no `git push`, no
`--force` (やってはいけないこと #2). If you need to recover the
discarded state, retrieve it from `git reflog` on the host.

### Surfaces (#37)

The bot listens on three GitHub comment surfaces. All three resolve back
to the same Project v2 item — the **parent Issue** — so the in-process
mutex, worktree reuse, and per-thread caps stay keyed on the work item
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

Any other Status (`Ready`, `In Progress`, `Done`, `Failed`) is **not** a
trigger — the poller does not even fetch comments for items in those columns.
The dispatcher additionally early-aborts if it ever receives an event with an
unsupported or empty Status (#30 やってはいけないこと #4): defaulting to a mode
would risk pushing PR Ops actions to a Backlog item or vice versa.

## Worktree resolution (#89 — 1 issue = 1 worktree)

Each Issue has exactly one worktree on disk, shared across both the bot
(Backlog Q&A / Issue Ops, In Review PR Ops) and the coding flow runner
(Project v2 dispatch). The directory is named
`<workspace>/<repo>/<repo>--feat-issue-<N>-<hash>` and is created on
first contact with the Issue — whichever path (bot or flow) runs first
calls `worktree.AddIssueWorktree` (in-process; see #102 below);
subsequent runs reuse it.

### Auto-clone on first mention (#106)

**`<workspace>/<repo>/main` を事前に手動 clone しておく必要はありません。** bot への mention または flow runner が新規 repo の worktree を作ろうとしたとき、`<workspace>/<repo>/main` が存在しなければ symphony が自動的に `git clone https://github.com/<owner>/<repo>.git` を実行します (`EnsureMain`)。clone には GitHub App installation token を使い、トークンはコマンドライン引数や origin URL には残りません (tmp gitconfig `http.extraHeader` 方式)。clone 失敗時は partial ディレクトリを残さず削除してから失敗コメント (`worktree_ensure_clone` ステージ) を Issue に投稿します。詳細は [`docs/worktree.md`](worktree.md) を参照してください。

The two execution paths cooperate on a single Claude conversation:

- The **bot** opens the session on the first mention (assigns
  `session_id`, persists it in `bot_threads`) and `--resume`s on every
  subsequent mention.
- The **flow runner**, when it picks up the same Issue, looks up
  `bot_threads.session_id` via `runner.SessionLookup`. When a session
  already exists it (a) runs `/compact` as a preflight if the recorded
  `usage.input_tokens` is above
  `SYMPHONY_RUNNER_COMPACT_THRESHOLD_TOKENS` (default `120000`), then
  (b) `--resume`s that session. Without a prior bot session the runner
  starts fresh with its usual `--session-id <uuid>`.

There is **no separate `bot/issue-<N>-<hash>` branch anymore.** The old
Issue Ops path used to create a throwaway `bot/issue-*` branch; #89
unified everything onto the flow runner's `feat/issue-<N>-<hash>`
naming so a `Backlog → In Review` transition does not need cache
invalidation — bot and flow see the same files and the same Claude
context.

| Mode      | Worktree path                                         | Worktree resolution             |
|-----------|-------------------------------------------------------|---------------------------------|
| Issue Ops | `<workspace>/<repo>/<repo>--feat-issue-<N>-<hash>`    | Glob the workspace first; on miss, `worktree.AddIssueWorktree` (in-process, NOT idempotent — never call twice for the same Issue). Branch is `feat/issue-<N>-<hash>` cut off `main` HEAD. |
| PR Ops    | `<workspace>/<repo>/<repo>--feat-issue-<N>-*`         | Same worktree as Issue Ops. The bot does NOT spawn a parallel worktree for an in-flight PR (#19 やってはいけないこと #1). When several `feat-issue-<N>-*` worktrees exist (e.g. a stale closed PR's tree is still on disk), the most-recently-modified one wins. |
| Flow run  | `<workspace>/<repo>/<repo>--feat-issue-<N>-<hash>`    | Same path. The flow runner calls the same `worktree.AddIssueWorktree` shared with the bot. |

A status transition (`Backlog → In Review`) no longer bypasses the
cache: the worktree is the same on both sides of the transition. The
cache key was rewritten in #89 to drop `Status` so Issue Ops and PR Ops
share a single entry per `(NameWithOwner, Number)`.

### /compact preflight (#89)

Long-running bot conversations can push `usage.input_tokens` past
Claude Code's effective context, at which point the next `--resume`
will fail or get truncated silently. The flow runner therefore runs
`claude --resume <sid> -p /compact` inside the sandbox **before** its
main turn when:

1. A previous bot session is bound to the Issue (looked up via
   `runner.SessionLookup` → `bot.ThreadStore`).
2. The most recent `result` / `assistant` event in
   `~/.claude/projects/<encoded-cwd>/<sid>.jsonl` reports a total of
   `input_tokens + cache_read_input_tokens + cache_creation_input_tokens`
   over the threshold.

`SYMPHONY_RUNNER_COMPACT_THRESHOLD_TOKENS` (default `120000`, set to
`0` to disable) gates the preflight. /compact failures are
best-effort: the main run still proceeds with the un-compacted
session. The /compact subprocess is capped at 5 minutes (or
`SYMPHONY_RUNNER_CLAUDE_TIMEOUT`, whichever is smaller) so a hung
preflight cannot eat the main run's clock budget.

### Daemon-startup self-heal (#111)

Claude stores its transcript at `~/.claude/projects/<encoded-cwd>/<session_id>.jsonl`, where `<encoded-cwd>` is the worktree path with both `/` and `.` replaced by `-` (e.g. `/home/u/.symphony/repo/wt` → `-home-u--symphony-repo-wt`; the `.` replacement was missing pre-#114 and silently broke ~/.symphony/ worktrees — see [issue #114](https://github.com/rengotaku/symphony/issues/114)). If the worktree base is renamed (e.g. a refactor moves `~/Workspace/<repo>/...` to `~/.symphony/<repo>/...` as in #102) the physical JSONL stays at the old encoded dir while `bot_threads.worktree_path` is updated to the new path, and `claude --resume <uuid>` at the new cwd fails with `No conversation found with session ID`.

The daemon walks `bot_threads` once at startup (before any poller starts) and clears `session_id` on rows whose `<ClaudeProjectsDir(home, worktree_path)>/<session_id>.jsonl` is missing — the next mention on that thread mints a fresh UUID instead of resuming a stale one. The pass is best-effort: SQLite or filesystem errors log WARN and the daemon still boots. A 0-byte JSONL counts as present (a claude session that has just started has not flushed yet) — only `os.IsNotExist` triggers invalidation.

The pass does not migrate the JSONL itself; session continuity across a base rename is intentionally not preserved (see #111 for the trade-off — continuity recovery was deferred as a low-ROI follow-up because base renames are a rare event).

## Concurrency

### Worker pool — parallel mention dispatch (#138, #408)

The bot poller dispatches `sink.Handle` calls through a **worker pool** bounded
by `SYMPHONY_BOT_MAX_CONCURRENT_RUNS` (default **3**). This means up to N
mention events from different threads — including threads in different
repositories — can be processed simultaneously.

| Setting | Env var | Default | Effect |
|---------|---------|---------|--------|
| `BotMaxConcurrentRuns` | `SYMPHONY_BOT_MAX_CONCURRENT_RUNS` | `3` | Number of worker goroutines that run `sink.Handle` in parallel. Raise for higher throughput; lower if Claude API rate limits or SQLite write contention become a concern at scale. |
| TOML | `[bot] max_concurrent_runs` | same | TOML equivalent; env wins when both are set. |

**Decoupled detection and execution (#408)**: The poller maintains an internal
bounded channel (capacity = `BotMaxConcurrentRuns × 64`) between the detection
loop (`submitHandle`) and the worker goroutines. `submitHandle` enqueues
non-blockingly under realistic loads, so a long Claude run on one repository
no longer stalls comment-fetching for other repositories. Back-pressure only
kicks in when the channel buffer is exhausted — a deep flood the operator
likely wants to throttle anyway.

**No event drop**: When the buffer is fully saturated the caller does block
on the enqueue, but no event is ever silently dropped because of pool
congestion; the detection loop pauses until a worker frees a slot.

**Cursor advance**: The repo cursor (`last_seen_comment_id`,
`last_polled_at`, `last_etag`) is **not** advanced until all Handle calls
from the current tick complete (`sync.WaitGroup` wait). This preserves
at-least-once delivery: a transient Handle failure is logged, and the
cursor advances past the comment regardless (same semantics as the
pre-#138 serial path), but no Handle can lose a comment because the cursor
raced ahead of it. Note that after #408 the WaitGroup still counts each
event submitted by a tick — the per-event Done() fires from the worker
goroutine after Handle returns, regardless of which tick enqueued it.

**Log interleave**: Because multiple Handle calls run in parallel, `stdout`
log lines from different mentions will be interleaved. Each log line carries
structured fields (`comment_id`, `thread`, `session_id`, `started_at` /
`finished_at` in `metrics`) so you can reconstruct per-mention timelines
with `grep` or a log viewer.

**Shutdown**: When the poller's context is cancelled, `submitHandle` stops
accepting new events. Workers keep draining the queue, and any Handle calls
already executing continue running. The poller waits up to
`SYMPHONY_RUNNER_CLAUDE_TIMEOUT` (default 30 minutes) for the queue to drain
and in-flight handles to finish, then closes the queue so the worker
goroutines exit cleanly. This avoids killing in-progress claude runs
mid-stream.

### Per-thread mutex

When the dispatcher accepts a mention it acquires a **per-thread in-process
mutex** (#93). A concurrent second mention on the same thread — for example a
rapid double-post — fails the `TryLock` and is silently dropped with a 😕
reaction so the user sees that the bot acknowledged the mention. The
worker pool does **not** change this behaviour: two goroutines handling
mentions on the **same** thread will still contend on the per-thread mutex
and the second will be silent-dropped.

The mutex is held for the duration of the entire dispatch (worktree resolve,
session acquire, claude run, reply post) and released via `defer` so a
crashed or timed-out run never leaves the mutex permanently locked. The guard
is in-process only — sufficient for the current single-daemon deployment. A
future multi-daemon (blue-green / HA) setup would require a persistent
exclusive lock (e.g. a `bot_threads.is_processing` DB column).

## Cost / turn caps

Each thread has a rolling 24-hour window with a per-thread turn cap
(`SYMPHONY_BOT_MAX_TURNS_PER_WINDOW`, default 20) and a token cap
(`SYMPHONY_BOT_TOKEN_CAP_INPUT` / `SYMPHONY_BOT_TOKEN_CAP_OUTPUT`). When
either is exceeded, the dispatcher posts a one-off warning and skips
further mentions on that thread until the window rolls over.

### Scope (#89)

All three knobs — short-burst cooldown
(`SYMPHONY_BOT_COOLDOWN`, default 60s), per-window turn cap, and
token caps — apply **only** to bot mention dispatches (`qa` /
`issue_ops` / `pr_ops`). The coding flow runner does not consult any
of them: a cooldown triggered by a 🛑 reaction on a Q&A reply does
**not** prevent the flow runner from picking up the same Issue when
its Project status transitions to `In Progress`. This is deliberate —
the cooldown is a "shut the bot up briefly after the last reply"
knob, and the flow runner is driven by explicit Project moves rather
than chatter, so the same gate would mostly fire spuriously there.

### Mention received feedback (#46, updated #109, #475)

When a mention arrives, the bot immediately adds a 👀 (`eyes`) reaction
to the mention comment at `Handle()` entry — before any guard checks
(quota / cooldown / turn-cap) run — so every incoming mention gets
visible feedback regardless of the outcome. The reaction covers all
three surfaces: Issue conversation, PR conversation, and PR review-line.

The 👀 reaction is **fail-stop**: if the POST fails (5xx, missing
`reactions:write` scope, ...), the dispatcher returns early and marks
the mention as failed (`markMentionFailed`) rather than proceeding
without feedback.

> **History**: #46 introduced the 👀 reaction for PR surfaces only,
> reasoning that Issue replies arrive quickly enough to serve as their
> own feedback signal. In practice (#96), users found Issue mentions
> also appeared unacknowledged during the run, so #109 extended the
> 👀 reaction to Issue conversation threads as well. #475 moved the
> 👀 add from the post-guard dispatch path to `Handle()` entry and
> made it fail-stop; the cooldown reaction spec was settled in #491.

### Cooldown skip feedback (#87, spec updated #491)

A mention arriving inside the short-burst cooldown window is silently
dropped — the dispatcher does NOT post a reply comment (the silent-drop
is intentional; bursty re-mentions like `@s ...` immediately after a
reply should not pile up extra noise). Since 👀 is added at `Handle()`
entry before guards run, the user will see **both 👀 and 😕** on the
mention comment: 👀 indicates the bot received the mention, 😕 indicates
it was throttled and will not generate a reply. The simultaneous display
of 👀 + 😕 is intentional (#491, candidate B) — each reaction serves a
distinct purpose and both apply on a cooldown drop.

The 😕 reaction is **best-effort**: a failure to POST the reaction (5xx,
missing `reactions:write` scope, ...) is logged at WARN and the silent
drop still takes effect. Unlike the entry-point 👀, a 😕 failure does
not trigger fail-stop — the drop is already committed and the only cost
is the user missing the throttle signal, not unexpected processing.
GitHub's Reactions API is idempotent on `(user, content, comment_id)`
so a 3-burst inside the same cooldown window will POST 3 times safely
(the second and third return HTTP 200 instead of 201, both treated as
success). `ThrottleSkipTurnCap` and `cost-cap skip` paths already post
a one-off warning comment, so they intentionally skip the cooldown
reaction — only the silent-drop path needs it.

### Auto-triggered mentions (#492, Refs: #475)

In addition to user-origin mentions (comments posted by humans on GitHub),
the bot can receive **synthetic MentionEvents** constructed internally
without a backing GitHub comment. The only current source is
`InReviewCIRunner` (`internal/bot/in_review_ci.go`), which:

1. Detects that a linked PR's CI is failing.
2. Constructs a `MentionEvent{Body: "ci.pass", AutoTriggered: true}` with
   no `CommentID` (zero value — no GitHub comment exists).
3. Submits it directly to the dispatcher, bypassing the poller entirely.

**Reaction policy for auto-triggered mentions**: No reaction is posted.
`commenter.go:reactionEndpoint()` returns `ok=false` whenever
`ev.CommentID == 0`, causing both `AddMentionReaction` and
`AddCooldownReaction` to no-op. This is correct — there is no user
comment to react to, and the "拾われた" feedback is meaningless without
a human-visible comment to attach it to.

**Reaction loop prevention**: All three poller paths that can produce
user-origin MentionEvents guard against bot-authored comments before
calling `ParseMention`:

| Poller path | Filter site | Code reference |
|-------------|-------------|----------------|
| Issue / PR conversation comments (`pollRepo`) | `c.IsBot()` → `continue` | `poller.go:L1351` |
| PR review-line comments (`pollPRReviewStream`) | `c.IsBot()` → `continue` | `poller.go:L1538` |
| PR review submissions (`pollPRReviewSubmissionStream`) | `r.IsBot()` → `continue` | `poller.go:L1699` |

`Comment.IsBot()` returns `true` when `User.Type == "Bot"` (the GitHub
App identity) or when the login ends with `[bot]` (Decision Log #13 in
`comments.go:L284-296`). Because `MentionEvent` generation requires
passing this filter, a bot-authored comment can **never** produce a
`MentionEvent` — reaction loops are structurally impossible regardless
of what text the bot posts.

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

The bot's sandbox `GH_TOKEN` is, by default, a freshly-minted GitHub App
installation token (~1h TTL) for **every mode** (#76).

**#264 escape hatch — `SYMPHONY_SANDBOX_BOT_PAT`:** when set, the
sandbox's `GH_TOKEN` is sourced from this long-lived Fine-grained PAT
instead of the installation token. The daemon still mints installation
tokens for the worktree clone / `git fetch` codepaths (#102) — only the
sandbox-side `GH_TOKEN` changes. This closes a TTL race seen on long PR
Ops turns: the installation token snapshot baked at bwrap exec expires
~1h later, and `git push` / `gh api` calls at the tail of a long claude
run started returning 401 once the run exceeded that window (PR #258
discussion `r3291604004`). Daemon-side worktree clone keeps the App
identity (least privilege, short-lived); sandbox-side keeps a stable
long-lived identity (one PAT instead of a refresh dance at exec time).

Recommended PAT scope (Fine-grained, **1-year expiry**):

- Repository access: **All repositories owned by you**
- Permissions: Contents R&W, Pull requests R&W, Issues R&W, Actions R&W
- Discussions: **excluded** intentionally

The PAT is read from `SYMPHONY_SANDBOX_BOT_PAT` env or
`[bot] sandbox_pat = "..."` in `~/.config/symphony/config.toml`. When
unset, the legacy #76 installation-token-only path is preserved.

- **All modes** (`qa` / `issue_ops` / `pr_ops`) — the sandbox `GH_TOKEN`
  is the PAT when configured, otherwise the App installation token. `gh`,
  `git push`, and the GraphQL clients all run as the configured identity.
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

When `SYMPHONY_SANDBOX_BOT_PAT` is configured the freshness floor still
applies to the daemon-side mint (worktree clone), but the sandbox-side
`GH_TOKEN` becomes the long-lived PAT and the floor is moot for the
sandbox — the PAT outlives any single claude run by an order of
magnitude.

## Dirty-worktree footer (#264)

After a PR Ops claude turn completes, the dispatcher runs
`git status --porcelain` inside the worktree and, when uncommitted edits
remain, appends a `git diff --stat` block (wrapped in a `<details>`
toggle) to the reply that gets posted on the PR thread. The point is
to make a "claude edited but forgot to push" mistake visible to the
human reviewer in the same comment they would otherwise read past.

The detection is best-effort: a missing `git` binary, an unreadable
worktree, or a Q&A / Issue Ops mention (which is not supposed to edit
files) yields no footer. Pool-path turns (`pool_enabled=true`) are out
of scope for the initial cut — the dispatcher does not have direct
access to the pool process's worktree path at reply time. The non-pool
dispatch path is the default (`pool_enabled` defaults to `false`).

### Worktree create / fetch (#102)

Worktree clone and the `/codereset` `git fetch origin <base>` step
both run inside the daemon process via the `internal/worktree`
package. The installation token rides as
`http.extraHeader: Authorization: Basic <b64(x-access-token:<token>)>`
sourced from a per-call temporary git config file (mode 0600,
`defer os.Remove`). The temp file is wired in via
`GIT_CONFIG_GLOBAL=<tmp>` plus `GIT_CONFIG_SYSTEM=/dev/null` so neither
the host's user config nor system config can interfere with the
auth header. The `origin` remote URL is the clean
`https://github.com/<owner>/<repo>.git` — the token is **never**
written into the remote URL or persisted to disk. SSH-origin
deployments are unaffected because the package only touches
`https://github.com/...` URLs; an SSH `origin` keeps its existing
key-based auth path. The standalone `wt` binary is still usable for
manual operations (`wt tree add`, `wt tree list`) — symphony just no
longer shells out to it. The interim #101 token-bake step
(`origin_refresh.go`) was removed in #102.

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

### Active Runs in the web UI (#74, #89)

A live bot turn appears in `/runs/live` next to coding flow runs, tagged
with a kind badge so the two are visually distinct. Since #89 the
badges read **QA** for bot Q&A / Issue Ops / PR Ops turns and **impl**
for flow runs (Project v2 dispatch); the underlying stored values
remain `bot` / `flow` so existing log paths and filter URLs stay
stable. When `runner.RunBot` boots the per-run `tinyproxy`,
`internal/proxy.Manager` also writes a sidecar
`~/.config/symphony/run/<stem>.run.json` carrying
`{kind: "bot", log_path: ".../logs/bot/<stem>.log"}`. `scanActiveRuns`
reads the sidecar and joins it back to the actual log path, which is
why the bot subdirectory does not break Active Runs the way it would
under the legacy `<LogsDir>/<run_id>.log` convention. Clicking a bot
row opens `/runs/live/<run_id>` and streams the same transcript via
SSE.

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

## `/clarify` 仕様レビュー (#410)

`/clarify` は **明示的にユーザーが起動する** スラッシュコマンドで、issue
本文の仕様レビュー（曖昧表現・未確定 marker・親子矛盾の検出）を Claude
に依頼する。Status とは無関係に動作するので、Backlog でも Discussion
でも実行できる。

> 旧 "First thing 自動検証" (#124) は Project v2 Status `First thing`
> への遷移を契機に発火していたが、暗黙的トリガーで意図せず走るケースが
> あったため #410 でスラッシュコマンド化された。Status 検知・自動 Status
> 遷移はすべて撤去済み。

### 使い方

```
@s:opus /clarify
```

- `@<alias>:<model>` の `:<model>` は省略可（既定値の sonnet が使われる
  が、`/clarify` 自体は内部的に opus に強制される）。
- 引数は不要。本文は無視される。
- 認可ユーザー（`SYMPHONY_BOT_ALLOWED_AUTHORS`）のみが起動できる。それ
  以外はパース段階で silent-drop される（mention 共通の挙動）。

### フロー

1. ディスパッチャは `/clarify` を検出すると、`ClarifyRunner.Dispatch` を
   `MentionEvent` 付きで呼び出す。Q&A pipeline には進まない。
2. ランナーは以下を順に行う:
   - **Issue fetch** — classic PAT で `GET /repos/{owner}/{repo}/issues/{n}`
     を取得し、本文 / タイトル / `parent_issue_url` を抜き出す。
   - **Parent + closed siblings** — `parent_issue_url` がある場合は親
     issue 本文と closed な兄弟 sub-issue 群を fetch する（open 兄弟は
     対象外、まだスコープが変わる可能性があるため）。
   - **Context docs sync** — `~/.symphony/context/<owner>/<repo>/<top-level-parent>/`
     を確認し、未生成なら `_index.md` と `<number>.md` を再生成。
   - **Prompt** — `runner.BuildClarifyPrompt` で「仕様の穴」検出用プロン
     プトを組み立てる（決断ポイント 0〜3 件、0 件が "正しい出力" であ
     ることを明示）。
   - **Run** — `runner.RunBot` を opus 固定で実行。新しい session UUID
     を毎回発行する（resume はしない）。ログは `~/.config/symphony/logs/clarify/`。
   - **Post** — `🤔 /clarify 仕様レビュー (model: <alias>, attempt: 1)`
     を見出しに結果コメントを投稿する。Claude が決断ポイント 0 件と判
     定した場合は `仕様判断ポイントは検出されませんでした。` を返す。
3. Status は **絶対に変更しない**。`/clarify` は Backlog でも Discussion
   でも同じ振る舞いで、終了後も元の Status に残る。

### エラー処理

Claude の起動・通信に失敗した場合:
- `metrics` テーブルに `issue_kind = "clarify"`, `status = "error"` の行
  を残す。
- `⚠️ /clarify 仕様レビューが失敗しました (cause: …)` を issue にコメ
  ントする（best-effort、投稿失敗時もログのみ）。
- Status は変更しない。ユーザーが再度 `/clarify` を打てば再実行できる
  （per-item cap は撤去済み）。

### コメント漏えいガード

結果コメントは投稿前に `AssertNoLeak` を通り、`$HOME` パスや `.ssh/`
の断片、token 代入が GitHub に漏れないことを保証する。

### メトリクス

| Column | Value |
|---|---|
| `issue_kind` | `clarify` |
| `status` | `success` \| `error` |
| `attempt` | 常に `1`（retry なし） |
| `decision_count` | Claude 応答に含まれる `### 決断ポイント` の数 |

`issue_kind = "clarify"` は bot Q&A の turn quota とは独立した分類で、
QA quota の消費にはカウントされない。

### Context docs (#261)

`/clarify` 起動時にもトップレベル親 issue の context 文書
（`~/.symphony/context/<owner>/<repo>/<top-level-parent>/`）を
未生成であれば自動生成する。生成済みなら no-op。ディレクトリは
`--ro-bind` で sandbox に bind され、プロンプトから参照される。
詳細は [`docs/context-docs.md`](./context-docs.md) 参照。

## GitHub reactions 凡例 (#250)

The bot communicates state changes through GitHub reaction emojis.
Reactions are either **fail-stop** (👀 at `Handle()` entry — a POST
failure aborts the mention) or **best-effort** (😕 and all other
reactions — a 5xx or missing scope is logged at WARN and the underlying
drop / accept still takes effect). Absence of a best-effort reaction is
not authoritative.

| Reaction | Posted by | Trigger | Meaning |
|----------|-----------|---------|---------|
| 👀 (`eyes`) | bot | Mention received at `Handle()` entry, before guard checks (`AddMentionReaction` in `internal/bot/commenter.go`). Covers Issue conversation, PR conversation, PR review-line. **Fail-stop**: POST failure aborts the mention. | "拾われた / 処理中" — the bot received the mention. On cooldown drop, 😕 is also added alongside this 👀. |
| 😕 (`confused`) | bot | Mention silently dropped (`AddCooldownReaction` in `internal/bot/commenter.go`). Three causes share this signal: (1) `[bot] cooldown` short-burst window (#87), (2) in-process per-thread mutex already held by a concurrent mention (#93), (3) `/retry` rejected on `infra`-class failures or unknown causes. For causes (1) and (2), 👀 is already present — the comment shows **👀 + 😕** together (#491). **Best-effort**: POST failure is logged at WARN; the drop proceeds regardless. | "聞こえたけど、いまは応答しない" — the bot saw the mention but is not replying. Wait for the cooldown to elapse, or fix the underlying cause and move the item to **Ready** manually. |
| 🚀 (`rocket`) | **human** | Read by `HasAllowedRocketReaction` in `internal/bot/skip_tasks.go` on the **issue body** to opt the item into the Backlog Phase 1 fast-path (#206). | "この issue を進めて" — opt-in marker. Only reactions from `SYMPHONY_BOT_ALLOWED_AUTHORS` count. The bot never posts 🚀 itself. |

Reactions the bot does **not** post: `+1`, `-1`, `laugh`, `hooray`,
`heart`. If you see these on a bot-authored comment, a human reacted to
it.

## Bot アカウントセットアップ (#471)

Symphony が item の処理を開始した際に投稿される「## Symphony 起動」コメントは、
`GH_BOT_TOKEN` が設定されていると bot 専用アカウント (`symphony-bot-rengotaku` 等)
から投稿されるように切り替わります。未設定の場合は `GH_CLASSIC_TOKEN` にフォールバックします。

### GH_BOT_TOKEN / `[bot] bot_token`

| 設定方法 | 例 |
|----------|----|
| 環境変数 | `GH_BOT_TOKEN=github_pat_xxxx` |
| config.toml | `[bot]` セクションに `bot_token = "github_pat_xxxx"` |

**env が設定されている場合は TOML より優先されます。**

### bot 用 Fine-grained PAT の作成手順

1. GitHub にて `symphony-bot-rengotaku` (または任意の bot アカウント) でサインイン
2. Settings → Developer settings → Personal access tokens → Fine-grained tokens → Generate new token
3. **Resource owner**: 対象リポジトリのオーナー
4. **Repository access**: 対象リポジトリのみ
5. **Permissions**:
   - Issues: **Read and write** (コメント投稿に必要)
6. 発行されたトークンを `GH_BOT_TOKEN` に設定

> `GH_CLASSIC_TOKEN` (従来のオーナーアカウントトークン) は他のコメント経路
> (失敗通知・成功通知・警告等) で引き続き使用されます。bot 用トークンは
> 「Symphony 起動」コメントのみに使われます。他コメントの主体切り替えは
> 別 issue に切り出す予定です。

### 未設定時の挙動

`GH_BOT_TOKEN` が設定されていない場合、「Symphony 起動」コメントは従来通り
`GH_CLASSIC_TOKEN` (オーナーアカウント) から投稿されます。フェイルファストには
なりません — 既存デプロイへの後方互換を維持するためです。

## Out of scope (#30)

- A `@<bot> revert` command to roll back a misfired bot push. Tracked as a
  separate sub-issue under the parent #12.
- Manual mode override (e.g. `@<bot> --qa-only` to suppress operations).
- Comment compaction for long-running threads (#12 残スコープ).
- Direct PR creation from a Backlog thread (the symphony coding flow
  remains the only path Backlog → PR).
