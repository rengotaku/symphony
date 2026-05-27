#!/bin/zsh
# Symphony PostToolUse hook (matcher=Bash): record git write actions
# claude executes during a bot run. The Stop hook + dispatcher use this log
# to decide whether a salvage retry / fallback comment is needed (#50).
#
# Scope after #416: this hook ONLY records `git push`. Every `gh` invocation
# (read + write) is captured by the PATH shim at sandbox/bin/gh — it writes
# `kind:"gh_invoke"` lines to the same $SYMPHONY_ACTION_LOG with an
# `is_write:true|false` tag the salvage hook reads. Recording gh writes
# twice (here + via the shim) would double-count rows in github_api_calls,
# so the gh_* matchers were removed in #416.
#
# Input (stdin): PostToolUse JSON envelope from Claude Code, e.g.
#   {
#     "hook_event_name": "PostToolUse",
#     "tool_name": "Bash",
#     "tool_input":   {"command": "git push origin HEAD"},
#     "tool_response":{"exit_code": 0, "stdout": "...", "stderr": "..."}
#   }
#
# Recorded when ALL of the following hold:
#   - SYMPHONY_ACTION_LOG points at a writable file (set by bot dispatch)
#   - tool_name == "Bash"
#   - tool_response.exit_code == 0  (failed commands do not count as actions)
#   - tool_input.command matches `git push`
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

# #416: gh writes are now captured by the PATH shim (sandbox/bin/gh) with
# `kind:"gh_invoke"` + `is_write:true`. Only git_push remains here so the
# #50 salvage gate still sees a write event when claude pushes commits via
# raw `git`.
if printf '%s' "$CMD" | grep -Eq '(^|[^[:alnum:]_])git[[:space:]]+push\b'; then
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
