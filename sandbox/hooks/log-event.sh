#!/bin/bash
# Symphony hook logger: writes one JSON line per hook firing to $SYMPHONY_EVENT_LOG.
# Used by sandbox/settings.json for all observable hook events.
#
# Behavior:
#   - argv[1] is the hook event name (e.g. PreToolUse, SessionStart, ...)
#   - stdin contains the hook input JSON delivered by Claude Code
#   - output line: {"ts":"<RFC3339>","hook":"<name>","data":<input json or null>}
#
# Failure isolation: errors are swallowed so hook firing never blocks claude.
# Newlines in INPUT are stripped to keep one JSON line per firing; valid hook
# JSON encodes literal newlines as \n inside strings, so this is safe.

set +e

TARGET="${SYMPHONY_EVENT_LOG:-${PWD}/.symphony-events.jsonl}"
HOOK="${1:-unknown}"
TS="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)"

INPUT="$(cat 2>/dev/null)"

case "$INPUT" in
    '{'*|'['*) PAYLOAD="$INPUT" ;;
    *)         PAYLOAD='null' ;;
esac

PAYLOAD="${PAYLOAD//$'\n'/}"
PAYLOAD="${PAYLOAD//$'\r'/}"

printf '{"ts":"%s","hook":"%s","data":%s}\n' "$TS" "$HOOK" "$PAYLOAD" >> "$TARGET" 2>/dev/null

exit 0
