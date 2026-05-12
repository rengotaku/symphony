#!/bin/zsh
# Symphony Stop hook: write SYMPHONY_NO_ACTION_FLAG when the bot run
# finished without recording any GitHub/git write action in
# SYMPHONY_ACTION_LOG. The dispatcher reads the flag after claude exits
# and decides whether to issue a salvage retry / fallback comment (#50).
#
# Behavior:
#   - Both env vars unset → bot path is not active; exit 0 (no-op).
#   - Action log file is non-empty (at least one recorded action) →
#     remove the flag file (or never create it) and exit 0.
#   - Action log file is empty or missing → write "1\n" to the flag file
#     so the dispatcher can detect the no-action condition.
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

if [[ -n "$LOG" && -s "$LOG" ]]; then
    # Action was recorded: clear the flag if it was previously set so a
    # stale earlier-Stop value cannot trick the dispatcher.
    : > "$FLAG" 2>/dev/null
    exit 0
fi

# No action recorded (or no log path) → set the flag.
printf '1\n' > "$FLAG" 2>/dev/null

exit 0
