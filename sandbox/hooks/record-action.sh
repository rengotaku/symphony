#!/bin/zsh
# Symphony PostToolUse hook (matcher=Bash): record GitHub/git write actions
# claude executes during a bot run. The Stop hook + dispatcher use this log
# to decide whether a salvage retry / fallback comment is needed (#50).
#
# Input (stdin): PostToolUse JSON envelope from Claude Code, e.g.
#   {
#     "hook_event_name": "PostToolUse",
#     "tool_name": "Bash",
#     "tool_input":   {"command": "gh issue comment 7 --body ..."},
#     "tool_response":{"exit_code": 0, "stdout": "...", "stderr": "..."}
#   }
#
# Recorded when ALL of the following hold:
#   - SYMPHONY_ACTION_LOG points at a writable file (set by bot dispatch)
#   - tool_name == "Bash"
#   - tool_response.exit_code == 0  (failed commands do not count as actions)
#   - tool_input.command matches one of the write-action patterns below
#
# Patterns (regex, applied to the full command string so heredoc / pipelines
# embedded inside `bash -c "..."` are still caught):
#   - gh issue comment ...
#   - gh pr (comment|create|edit) ... [--body | --body-file]
#   - gh api ... /comments  ... (-X POST | --method POST)
#   - gh api ... /pulls/... -X PATCH (PR body edits via REST)
#   - git push ...
#   - git commit (only counts as action when paired with a later push; we log
#     the commit but the gatekeeper is push)
#
# Failure isolation: every error is swallowed so an exception inside this
# hook never aborts a claude run (#50 design rule: hook failures must not
# fail the run).

set +e
set +u

LOG="${SYMPHONY_ACTION_LOG:-}"
if [[ -z "$LOG" ]]; then
    exit 0
fi

INPUT="$(cat 2>/dev/null)"
if [[ -z "$INPUT" ]]; then
    exit 0
fi

TOOL_NAME="$(printf '%s' "$INPUT" | jq -r '.tool_name // empty' 2>/dev/null)"
if [[ "$TOOL_NAME" != "Bash" ]]; then
    exit 0
fi

EXIT_CODE="$(printf '%s' "$INPUT" | jq -r '.tool_response.exit_code // empty' 2>/dev/null)"
if [[ -n "$EXIT_CODE" && "$EXIT_CODE" != "0" ]]; then
    exit 0
fi

CMD="$(printf '%s' "$INPUT" | jq -r '.tool_input.command // empty' 2>/dev/null)"
if [[ -z "$CMD" ]]; then
    exit 0
fi

MATCHED=""

# Order: most specific → most general; first hit wins.
if printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])gh[[:space:]]+issue[[:space:]]+comment([[:space:]]|$)'; then
    MATCHED="gh_issue_comment"
elif printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])gh[[:space:]]+pr[[:space:]]+comment([[:space:]]|$)'; then
    MATCHED="gh_pr_comment"
elif printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])gh[[:space:]]+pr[[:space:]]+(create|edit)\b'; then
    if printf '%s' "$CMD" | grep -Eq -- '--body(-file)?\b'; then
        MATCHED="gh_pr_body"
    fi
elif printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])gh[[:space:]]+api\b'; then
    if printf '%s' "$CMD" | grep -Eq '/(issues|pulls)/[^[:space:]]+/comments'; then
        if printf '%s' "$CMD" | grep -Eq -- '(-X[[:space:]]+POST|--method[[:space:]]+POST)'; then
            MATCHED="gh_api_comments_post"
        fi
    elif printf '%s' "$CMD" | grep -Eq '/pulls/[0-9]+(\b|[^/])'; then
        if printf '%s' "$CMD" | grep -Eq -- '(-X[[:space:]]+(PATCH|PUT)|--method[[:space:]]+(PATCH|PUT))'; then
            MATCHED="gh_api_pull_edit"
        fi
    fi
elif printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])git[[:space:]]+push\b'; then
    MATCHED="git_push"
fi

if [[ -z "$MATCHED" ]]; then
    exit 0
fi

TS="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)"
# Encode command via jq to escape quotes/newlines; truncate to 4 KB so an
# accidentally-large bash heredoc cannot blow up the log file.
SAFE_CMD="$(printf '%s' "$CMD" | head -c 4096 | jq -Rs . 2>/dev/null)"
if [[ -z "$SAFE_CMD" ]]; then
    SAFE_CMD='""'
fi

printf '{"ts":"%s","kind":"%s","command":%s}\n' "$TS" "$MATCHED" "$SAFE_CMD" >> "$LOG" 2>/dev/null

exit 0
