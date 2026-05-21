#!/bin/zsh
# Issue #219 確認 PoC entry point.
#
# 親 issue #219 のコメントスレッドで合意した「PoC を入れて (B) /compact 注入
# が stream-json mode で効くかと、(A) --resume 再起動後の usage 挙動を
# 確認する」を実行する。本 PoC では以下 2 シナリオを 1 回ずつ走らせる:
#
#   1. scenario=compact
#        bwrap+claude を 1 本起動して baseline turn を流し、`/compact` を
#        user message として注入し、後続 turn の usage を観測する。
#        → /compact が stream-json mode で解釈されるか / context が縮むか
#
#   2. scenario=resume
#        bwrap+claude (proc A) を session-id=S で起動 → baseline turn →
#        stdin close で終了 → bwrap+claude (proc B) を --resume S で
#        起動 → 後続 turn の usage を観測する。
#        → 別プロセスから --resume した直後の usage 挙動
#
# Usage:
#   ./scripts/poc-bwrap-pool-restart/run.sh [--scenario compact|resume|both]
#                                            [--baseline-turns N]
#
# 既定: --scenario both --baseline-turns 3

set -eu

SCRIPT_DIR="$(cd "$(dirname "${(%):-%N}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

SCENARIO="both"
BASELINE_TURNS=3
while [[ $# -gt 0 ]]; do
    case "$1" in
        --scenario) SCENARIO="$2"; shift 2 ;;
        --baseline-turns) BASELINE_TURNS="$2"; shift 2 ;;
        -h|--help)
            sed -n '2,28p' "$0"
            exit 0
            ;;
        *) echo "unknown arg: $1" >&2; exit 2 ;;
    esac
done

case "${SCENARIO}" in
    compact|resume|both) ;;
    *) echo "scenario must be compact/resume/both, got: ${SCENARIO}" >&2; exit 2 ;;
esac

STAMP="$(date +%Y%m%dT%H%M%S)"
RUN_BASE="/tmp/poc219-restart-${STAMP}-$$"
mkdir -p "${RUN_BASE}"

WORKTREE="${RUN_BASE}/worktree"
mkdir -p "${WORKTREE}"
(
    cd "${WORKTREE}"
    git init -q -b main
    git config user.email "poc@example.com"
    git config user.name "POC"
    printf '# POC worktree\n' > README.md
    git add README.md
    git commit -q -m "init"
)

HOOKS_LOG="${RUN_BASE}/hooks.log"
ACTION_LOG="${RUN_BASE}/action.log"
NO_ACTION_FLAG="${RUN_BASE}/no-action.flag"
STOP_ATTEMPTS="${RUN_BASE}/stop-attempts"
: > "${HOOKS_LOG}"
: > "${ACTION_LOG}"
: > "${NO_ACTION_FLAG}"
printf '0\n' > "${STOP_ATTEMPTS}"

ENCODED_WT="$(printf '%s' "${WORKTREE}" | sed 's|/|-|g; s|\.|-|g')"
CLAUDE_PROJECTS_DIR="${HOME}/.claude/projects/${ENCODED_WT}"
mkdir -p "${CLAUDE_PROJECTS_DIR}"

SANDBOX_DIR="${REPO_DIR}/sandbox"

BWRAP_ARGS_FILE="${RUN_BASE}/bwrap-args.txt"
POC_WORKTREE="${WORKTREE}" \
POC_HOOKS_LOG="${HOOKS_LOG}" \
POC_ACTION_LOG="${ACTION_LOG}" \
POC_NO_ACTION_FLAG="${NO_ACTION_FLAG}" \
POC_STOP_ATTEMPTS="${STOP_ATTEMPTS}" \
POC_SANDBOX_DIR="${SANDBOX_DIR}" \
POC_CLAUDE_PROJECTS="${CLAUDE_PROJECTS_DIR}" \
zsh "${SCRIPT_DIR}/build-bwrap-args.sh" > "${BWRAP_ARGS_FILE}"

DRIVER_OUT="${RUN_BASE}/driver"
mkdir -p "${DRIVER_OUT}"

echo "============================================================"
echo " POC #219 run"
echo "   STAMP            : ${STAMP}"
echo "   scenario         : ${SCENARIO}"
echo "   baseline_turns   : ${BASELINE_TURNS}"
echo "   worktree         : ${WORKTREE}"
echo "   sandbox_dir      : ${SANDBOX_DIR}"
echo "   hooks_log        : ${HOOKS_LOG}"
echo "   bwrap_args_file  : ${BWRAP_ARGS_FILE}"
echo "   driver_outdir    : ${DRIVER_OUT}"
echo "============================================================"

python3 "${SCRIPT_DIR}/driver.py" \
    --bwrap-args-file "${BWRAP_ARGS_FILE}" \
    --worktree "${WORKTREE}" \
    --hooks-log "${HOOKS_LOG}" \
    --action-log "${ACTION_LOG}" \
    --no-action-flag "${NO_ACTION_FLAG}" \
    --outdir "${DRIVER_OUT}" \
    --scenario "${SCENARIO}" \
    --baseline-turns "${BASELINE_TURNS}"

ln -snf "${RUN_BASE}" "${SCRIPT_DIR}/.last-run" 2>/dev/null || true
echo ""
echo "[done] artifacts: ${RUN_BASE}"
echo "       driver summary: ${DRIVER_OUT}/summary.json"
