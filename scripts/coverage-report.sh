#!/usr/bin/env bash
# Render a per-package coverage table (GitHub-flavoured Markdown) from a Go
# coverage profile produced by `go test -coverprofile`.
#
# Usage: scripts/coverage-report.sh [coverage.out] [baseline]
#   coverage.out  path to the coverage profile (default: coverage.out)
#   baseline      optional baseline %; when given, a Δ vs the total is shown
#
# Per-package coverage is computed from statement counts in the profile (not a
# naive average of per-function percentages), so the numbers match `go tool
# cover` totals.
set -euo pipefail

profile="${1:-coverage.out}"
baseline="${2:-}"

if [[ ! -f "$profile" ]]; then
  echo "coverage-report: profile not found: $profile" >&2
  exit 1
fi

echo "| Package | Coverage |"
echo "|---|---:|"

# Profile line format: "path/to/file.go:start.col,end.col numStmts hitCount".
# Package = directory of the file. Coverage = covered statements / total.
awk '
  NR == 1 { next }                          # skip the "mode:" header line
  {
    split($1, parts, ":"); file = parts[1]
    pkg = file; sub(/\/[^/]*$/, "", pkg)
    total[pkg] += $2
    if ($3 > 0) covered[pkg] += $2
  }
  END {
    for (p in total) {
      pct = total[p] > 0 ? 100 * covered[p] / total[p] : 0
      printf "%s\t%.1f\n", p, pct
    }
  }
' "$profile" | sort | awk -F'\t' '{ printf "| %s | %s%% |\n", $1, $2 }'

total=$(awk '
  NR == 1 { next }
  { t += $2; if ($3 > 0) c += $2 }
  END { printf "%.1f", (t > 0 ? 100 * c / t : 0) }
' "$profile")

if [[ -n "$baseline" ]]; then
  delta=$(awk -v t="$total" -v b="$baseline" 'BEGIN { printf "%+.1f", t - b }')
  echo "| **Total** | **${total}%** (baseline ${baseline}%, Δ ${delta}pt) |"
else
  echo "| **Total** | **${total}%** |"
fi
