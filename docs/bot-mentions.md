# Bot Mention Grammar (unified slash form)

> クイックスタート（操作概要）: [`docs/bot-quickstart.md`](bot-quickstart.md)
> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

This document is the canonical reference for the `@<bot>` mention syntax after
the #195 unification. The previous grammar had two incompatible forms — bare
`@alias` with `/<command>` vs. `@alias:model` with a bare `command` token —
which created confusing interaction rules. The unified grammar makes `:<model>`
and `/<command>` fully orthogonal: either, both, or neither may appear.

## BNF

```
mention    = "@" alias [ ":" model ] [ " /" command [ " " args ] ]
alias      = <one of SYMPHONY_BOT_MENTION_ALIASES, default "symphony">
model      = <one of [bot.models] keys, e.g. "opus", "sonnet">
command    = <one of the registered slash commands, e.g. "retry", "codereset">
args       = <space-separated tokens, no "--" prefix>
```

The match is case-sensitive on the alias, case-insensitive on nothing — aliases
come from the operator config and are matched literally. The `:<model>` suffix
is validated against `[bot.models]`; an unknown suffix causes the whole
mention to be silently ignored. The `/<command>` is validated against the
registered command set; an unknown command causes the whole mention to be
silently ignored.

The grammar applies to **the first line of the comment only**. Lines after the
first are ignored for dispatch routing (they are still passed to Claude as the
full comment body for context).

## Matched forms

| Comment first line | Effect |
|--------------------|--------|
| `@symphony` | Q&A with default model |
| `@symphony:opus` | Q&A with the `opus` model |
| `@symphony /codereset` | `/codereset` command, default model |
| `@symphony:opus /codereset` | `/codereset` command, `opus` model |
| `@symphony /retry` | Retry with default model |
| `@symphony:opus /retry` | Retry with `opus` model |
| `@symphony /codereset reset-hard` | `/codereset` with arg `reset-hard` (future) |

## Unmatched forms (bot stays silent)

| Comment first line | Why unmatched |
|--------------------|---------------|
| `@symphony:opsu` | Unknown model alias |
| `@symphony:` | Empty model alias |
| `@symphony /unknown` | Unknown command |
| `@symphony/codereset` | Missing space separator before `/` |
| `@symphony codereset` | Missing `/` prefix on command |
| `@symphony:opus codereset` | Legacy form — **no slash**, treated as unmatched |

### Legacy-form hint (24h throttle)

The old grammar allowed `@alias:model command` (no slash). If the bot detects
this pattern it records a `bot.mention.legacy_form` event and **may** post a
single hint comment explaining the correct form — but only once per issue per
24 hours (keyed on `bot_threads.last_hint_at`). The hint is soft and
informational; it does not block or delay other processing.

Similarly, if the bot sees `@alias` followed by an unrecognised token that
looks like an attempted command (e.g. `@symphony tasks`), it records a
`bot.mention.unrecognized` event and may post the same hint comment on the
same 24h throttle.

## Arguments

Arguments follow the command token after a single space:

```
@symphony /codereset reset-hard
```

- Arguments are **space-separated tokens**.
- There is **no `--` prefix** convention; tokens are positional.
- The full argument string (everything after `/<command> `) is passed to the
  command handler as `SlashArgs`.

## Model selection

See the full table in `docs/bot.md#model-selection`. In brief: the `:<model>`
suffix is orthogonal to the `/<command>` suffix. Both, either, or neither may
appear. When no model is specified, `[bot] default_model` (or the first
`[bot.models]` entry) is used.

## Commands

| Command | Description |
|---------|-------------|
| `/codereset` | Resets the thread's worktree to `origin/<base>` and runs `git clean -fdx`. Host-side only, no sandbox. |
| `/retry` | Requests a retry of a Failed item. Accepted only for `auto` and `mention` failure classes. See `docs/retry.md` for the cause × command policy. |

Unknown commands are silently ignored — the bot does not reply, does not
react, and does not transition the Project status. The silence is intentional:
a typo'd command (`/codereset` → `/coedereset`) surfaces as silence so the
author notices and corrects it.
