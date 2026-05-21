#!/bin/zsh
# Issue #220 派生 PoC entry point.
#
# pool destroy 時に SessionEnd hook 完了を何で wait するべきかを観測する。
# 検証する終了戦略:
#
#   - stdin_close       : stdin EOF（graceful）
#   - sigterm_then_kill : SIGTERM → 猶予 → SIGKILL（issue #220 で採用予定）
#   - sigkill           : SIGKILL（negative case: SessionEnd が走らないこと確認）
#
# 計測値 (driver.py が summary.json に出す):
#   t_term_sent, t_sessionend_in_log, t_proc_exit, deltas, exit_code,
#   sessionend_fired (bool), new_hook_event_names
#
# Usage:
#   ./scripts/poc-bwrap-pool-session-end-wait/run.sh
#       [--strategy stdin_close|sigterm_then_kill|sigkill|all]
#       [--baseline-turns N]
#       [--sigterm-grace-s SEC]

set -eu

SCRIPT_DIR="$(cd "$(dirname "${(%):-%N}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

STRATEGY="all"
BASELINE_TURNS=2
GRACE_S=10
while [[ $# -gt 0 ]]; do
    case "$1" in
        --strategy) STRATEGY="$2"; shift 2 ;;
        --baseline-turns) BASELINE_TURNS="$2"; shift 2 ;;
        --sigterm-grace-s) GRACE_S="$2"; shift 2 ;;
        -h|--help) sed -n '2,22p' "$0"; exit 0 ;;
        *) echo "unknown arg: $1" >&2; exit 2 ;;
    esac
done

STAMP="$(date +%Y%m%dT%H%M%S)"
RUN_BASE="/tmp/poc220-sessionend-${STAMP}-$$"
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
echo " POC #220 (SessionEnd wait) run"
echo "   STAMP            : ${STAMP}"
echo "   strategy         : ${STRATEGY}"
echo "   baseline_turns   : ${BASELINE_TURNS}"
echo "   sigterm_grace_s  : ${GRACE_S}"
echo "   worktree         : ${WORKTREE}"
echo "   hooks_log        : ${HOOKS_LOG}"
echo "   driver_outdir    : ${DRIVER_OUT}"
echo "============================================================"

python3 "${SCRIPT_DIR}/driver.py" \
    --bwrap-args-file "${BWRAP_ARGS_FILE}" \
    --worktree "${WORKTREE}" \
    --hooks-log "${HOOKS_LOG}" \
    --action-log "${ACTION_LOG}" \
    --no-action-flag "${NO_ACTION_FLAG}" \
    --outdir "${DRIVER_OUT}" \
    --strategy "${STRATEGY}" \
    --baseline-turns "${BASELINE_TURNS}" \
    --sigterm-grace-s "${GRACE_S}"

ln -snf "${RUN_BASE}" "${SCRIPT_DIR}/.last-run" 2>/dev/null || true
echo ""
echo "[done] artifacts: ${RUN_BASE}"
echo "       driver summary: ${DRIVER_OUT}/summary.json"
