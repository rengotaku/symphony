#!/usr/bin/env bash
# Redact token-like secrets from log files in place before they are uploaded as
# CI artifacts (#603: "artifact に秘密情報を上げない"). Covers GitHub tokens and
# generic Authorization headers. This is a best-effort safety net, not a
# guarantee — never log secrets in plaintext in the first place.
#
# Usage: scripts/redact-secrets.sh FILE [FILE...]
set -euo pipefail

for f in "$@"; do
  [[ -f "$f" ]] || continue
  sed -i -E \
    -e 's/gh[opusr]_[A-Za-z0-9]{20,}/***REDACTED***/g' \
    -e 's/github_pat_[A-Za-z0-9_]{20,}/***REDACTED***/g' \
    -e 's/(([Aa]uthorization:[[:space:]]*)(token|Bearer)[[:space:]]+)[A-Za-z0-9._~+/=-]+/\1***REDACTED***/g' \
    -e 's#(://[^:@/[:space:]]+):[^@/[:space:]]+@#\1:***REDACTED***@#g' \
    "$f"
done
