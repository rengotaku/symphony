#!/bin/zsh
# Symphony Stop hook: write SYMPHONY_NO_ACTION_FLAG when the bot run
# finished without recording any GitHub/git write action in
# SYMPHONY_ACTION_LOG. The dispatcher reads the flag after claude exits
# and decides whether to issue a salvage retry / fallback comment (#50).
#
# Behavior:
#   - Both env vars unset → bot path is not active; exit 0 (no-op).
#   - Action log contains a write event (kind:"git_push" or any
#     kind:"gh_invoke" with is_write:true) → clear / never set the flag.
#   - Otherwise (log empty, missing, or only read-only gh_invoke lines) →
#     write "1\n" to the flag file so the dispatcher detects no-action.
#
# #416: the PATH shim (sandbox/bin/gh) appends one gh_invoke line per
# gh call — including read-only ones like `gh pr view`. The pre-#416
# heuristic of "non-empty log == action recorded" would treat a pure-read
# turn as if it had written something, defeating the #50 salvage gate. We
# now grep specifically for write markers: kind:"git_push" (any git push),
# or kind:"gh_invoke" with is_write:"true" (the shim tags writes
# explicitly).
#
# Failure isolation: hook errors are swallowed and we always exit 0. The
# Stop hook MUST NOT block claude from exiting (#50 design rule).
#
# Idempotency: this hook may fire multiple times if another Stop hook in
# the array (e.g. stop-ci-check.sh) issues `decision:block` and claude
# retries the Stop sequence. Each invocation reflects the current state
# of SYMPHONY_ACTION_LOG, so repeated runs converge on the right value
# at final exit.

set +e
set +u

FLAG="${SYMPHONY_NO_ACTION_FLAG:-}"
LOG="${SYMPHONY_ACTION_LOG:-}"

if [[ -z "$FLAG" ]]; then
    exit 0
fi

if [[ -n "$LOG" && -s "$LOG" ]] && \
   grep -Eq '"kind"[[:space:]]*:[[:space:]]*"git_push"|"kind"[[:space:]]*:[[:space:]]*"gh_invoke"[^}]*"is_write"[[:space:]]*:[[:space:]]*true' "$LOG" 2>/dev/null; then
    # A write event was recorded: clear the flag if it was previously set
    # so a stale earlier-Stop value cannot trick the dispatcher.
    : > "$FLAG" 2>/dev/null
    exit 0
fi

# No write event recorded (or no log path) → set the flag.
printf '1\n' > "$FLAG" 2>/dev/null

exit 0
