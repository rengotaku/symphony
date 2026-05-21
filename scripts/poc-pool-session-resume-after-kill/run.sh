#!/bin/zsh
# Issue #221 派生 PoC entry point.
#
# pool プロセス異常死時、同じ session_id で --resume すれば直前の会話履歴は
# 復元できるかを観測する。検証する終了戦略:
#
#   - kill_before_any_turn       : spawn 直後 SIGKILL (turn 未実行)
#   - sigkill_mid_partial        : 2nd turn の stream 中に SIGKILL
#   - sigterm_mid_partial        : 2nd turn の stream 中に SIGTERM (graceful)
#   - stdin_close_mid_partial    : 2nd turn の stream 中に stdin EOF
#   - sigkill_after_complete     : 2nd turn 完了後 SIGKILL（クリーン baseline）
#
# 計測する内容:
#   - 各タイミングでの session jsonl のサイズ・行数・末尾行 type
#   - kill 後の --resume <sn> 起動成否
#   - resume プロセスが「直前の user prompt を覚えているか」
#
# Usage:
#   ./scripts/poc-pool-session-resume-after-kill/run.sh
#       [--strategy <name>|all]
#       [--sigterm-grace-s SEC]

set -eu

SCRIPT_DIR="$(cd "$(dirname "${(%):-%N}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

STRATEGY="all"
GRACE_S=10
while [[ $# -gt 0 ]]; do
    case "$1" in
        --strategy) STRATEGY="$2"; shift 2 ;;
        --sigterm-grace-s) GRACE_S="$2"; shift 2 ;;
        -h|--help) sed -n '2,25p' "$0"; exit 0 ;;
        *) echo "unknown arg: $1" >&2; exit 2 ;;
    esac
done

STAMP="$(date +%Y%m%dT%H%M%S)"
RUN_BASE="/tmp/poc221-resume-${STAMP}-$$"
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
echo " POC #221 (session_id race) run"
echo "   STAMP            : ${STAMP}"
echo "   strategy         : ${STRATEGY}"
echo "   sigterm_grace_s  : ${GRACE_S}"
echo "   worktree         : ${WORKTREE}"
echo "   claude_projects  : ${CLAUDE_PROJECTS_DIR}"
echo "   driver_outdir    : ${DRIVER_OUT}"
echo "============================================================"

python3 "${SCRIPT_DIR}/driver.py" \
    --bwrap-args-file "${BWRAP_ARGS_FILE}" \
    --worktree "${WORKTREE}" \
    --claude-projects-dir "${CLAUDE_PROJECTS_DIR}" \
    --outdir "${DRIVER_OUT}" \
    --strategy "${STRATEGY}" \
    --sigterm-grace-s "${GRACE_S}"

ln -snf "${RUN_BASE}" "${SCRIPT_DIR}/.last-run" 2>/dev/null || true
echo ""
echo "[done] artifacts: ${RUN_BASE}"
echo "       driver summary: ${DRIVER_OUT}/summary.json"
