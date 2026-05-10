# GitHub Bot — Mention Dispatch

This document describes the bot feature that responds to `@<bot>` mentions on
issues and pull requests. It is operationally independent from the symphony
coding daemon, but they share the same SQLite store and worktree workspace.

## Trigger

The bot polls Project v2 (#4) for items in selected statuses and reads new
comments on each item. A comment fires the bot when:

1. The item is a tracked Project v2 entry.
2. The item's **Status** is `Backlog` or `In Review`.
3. The first line of the comment is exactly `@<alias>` (alias matching is
   strict; aliases come from `SYMPHONY_BOT_MENTION_ALIASES`, default
   `symphony`).
4. The author is not the bot itself (bot-authored comments are filtered).
5. No other mention is currently `Processing` for the same item (#29
   exclusive lock).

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

> **#30 follow-up:** the current cap counters are mode-agnostic. PR Ops
> turns are expected to consume an order of magnitude more input tokens
> than Q&A turns (code reading, CI log inspection), so the caps will need
> per-mode counters and per-mode limits. That schema migration is out of
> scope for the foundation PR and tracked separately.

## Credential model

The bot's sandbox receives two credentials:

- `SYMPHONY_SANDBOX_BOT_PAT` — a Fine-grained PAT used as `GH_TOKEN` inside
  the sandbox. **Currently read-only**: Q&A is the only mode that has a
  guaranteed-safe credential profile.
- The GitHub App's installation token — used by the host-side GraphQL /
  REST clients that drive Project v2 polling, comment posting, and
  (post-#30 follow-up) sub-issue creation.

> **#30 follow-up:** Issue Ops (`gh issue edit`, `addSubIssue` mutation)
> and PR Ops (`git push`) require a write-capable credential inside the
> sandbox. The agreed approach is to inject the GitHub App's installation
> token directly (rather than minting a second long-lived PAT) so commit
> author / PR comment author align with the bot identity. The wiring is a
> follow-up sub-issue.

> **#30 follow-up:** PR Ops also needs the streaming watchdog from the
> coding runner (`internal/runner/claude.go`) to tolerate long Edit/Bash
> loops without the current bot runner's 5-minute timeout. The mode
> dispatch foundation lives in this PR; the runner switch is a follow-up.

## Observability

Each turn appends one structured log line at level INFO with `mode`,
`thread`, `comment_id`, `session`, `resume`, `exit_code`, `input_tokens`,
`output_tokens`. The full sandbox transcript (stream-json + stderr) is
written to `~/.config/symphony/logs/bot/<thread>-<unix-ts>.log` so a single
thread is easy to grep across mentions.

## Out of scope (#30)

- A `@<bot> revert` command to roll back a misfired bot push. Tracked as a
  separate sub-issue under the parent #12.
- Manual mode override (e.g. `@<bot> --qa-only` to suppress operations).
- Comment compaction for long-running threads (#12 残スコープ).
- Direct PR creation from a Backlog thread (the symphony coding flow
  remains the only path Backlog → PR).
