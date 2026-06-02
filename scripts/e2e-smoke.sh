#!/bin/bash
# E2E smoke test: build symphony binary, start the web server, verify key API
# endpoints respond, then shut down.
#
# Usage: ./scripts/e2e-smoke.sh
# Exit: 0 on all checks pass, 1 on any failure
set -euo pipefail

E2E_ADDR="127.0.0.1:17117"
BINARY="./bin/symphony"
LOGFILE=$(mktemp /tmp/symphony-e2e-$(basename "$PWD").XXXXXX.log)
PID=""

cleanup() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  echo "=== symphony web log ===" >&2
  cat "$LOGFILE" >&2
  rm -f "$LOGFILE"
}
trap cleanup EXIT

echo "→ Building symphony binary..."
go build -o "$BINARY" .

echo "→ Starting symphony web at $E2E_ADDR ..."
SYMPHONY_WEB_ADDR="$E2E_ADDR" "$BINARY" web >"$LOGFILE" 2>&1 &
PID=$!

echo "→ Waiting for /healthz (timeout 15s)..."
deadline=$((SECONDS + 15))
while true; do
  if curl -sf "http://$E2E_ADDR/healthz" >/dev/null 2>&1; then
    echo "✓ /healthz up"
    break
  fi
  if ! kill -0 "$PID" 2>/dev/null; then
    echo "✗ symphony web exited early" >&2
    exit 1
  fi
  if [ $SECONDS -ge $deadline ]; then
    echo "✗ Timeout waiting for /healthz" >&2
    exit 1
  fi
  sleep 0.5
done

fail=0

check() {
  local label="$1" url="$2" grep_pattern="$3"
  local body
  body=$(curl -sf "$url" 2>/dev/null) || { echo "✗ $label: request failed" >&2; fail=1; return; }
  if [ -n "$grep_pattern" ] && ! echo "$body" | grep -q "$grep_pattern"; then
    echo "✗ $label: expected pattern '$grep_pattern' not found in response" >&2
    echo "  body: $body" >&2
    fail=1
    return
  fi
  echo "✓ $label"
}

check "/healthz"           "http://$E2E_ADDR/healthz"          '"status"'
check "/api/config/schema" "http://$E2E_ADDR/api/config/schema" '"type"'
check "/api/runs"          "http://$E2E_ADDR/api/runs"          ''

if [ $fail -eq 0 ]; then
  echo "→ All E2E smoke checks passed"
else
  echo "→ E2E smoke checks FAILED" >&2
  exit 1
fi
