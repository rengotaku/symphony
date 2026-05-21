#!/bin/zsh
# Issue #218 POC entry point.
#
# bwrap 内で long-running claude を起動し、stream-json で複数 turn を
# 連続注入する。観測対象:
#   1. 5 turn 連続で type=result が返るか
#   2. /tmp/poc2-hooks.log に Stop x5 / UserPromptSubmit x5 /
#      SessionStart x1 / SessionEnd x1 が記録されるか
#   3. 10 分 idle 後に追加 turn が応答するか
#   4. bwrap プロセスが claude 生存中ずっと alive のままか
#
# Usage:
#   ./scripts/poc-bwrap-pool/run.sh [--turns N] [--idle SECONDS] [--idle-after-turn N]
#
# 既定: 5 turn 後に 600 秒（10 分）idle、その後 1 turn 追加（合計 6 turn）。
#
# Output:
#   /tmp/poc2-*  および scripts/poc-bwrap-pool/.last-run/ にリンク
#   実行後に driver.py が summary.json を吐く。RESULT.md は別途手で書く。

set -eu

SCRIPT_DIR="$(cd "$(dirname "${(%):-%N}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"

TURNS=5
IDLE_SECONDS=600
IDLE_AFTER_TURN=5
while [[ $# -gt 0 ]]; do
    case "$1" in
        --turns) TURNS="$2"; shift 2 ;;
        --idle) IDLE_SECONDS="$2"; shift 2 ;;
        --idle-after-turn) IDLE_AFTER_TURN="$2"; shift 2 ;;
        -h|--help)
            sed -n '2,20p' "$0"
            exit 0
            ;;
        *) echo "unknown arg: $1" >&2; exit 2 ;;
    esac
done

STAMP="$(date +%Y%m%dT%H%M%S)"
RUN_BASE="/tmp/poc2-bwrap-pool-${STAMP}-$$"
mkdir -p "${RUN_BASE}"

WORKTREE="${RUN_BASE}/worktree"
mkdir -p "${WORKTREE}"
# Minimal git init so worktree-style commands inside claude don't immediately
# trip on "not a git repository". POC は実 PR worktree 相当を真似るのみで、
# 実際にコミットを行うわけではない。
(
    cd "${WORKTREE}"
    git init -q -b main
    git config user.email "poc@example.com"
    git config user.name "POC"
    printf '# POC worktree\n' > README.md
    git add README.md
    git commit -q -m "init"
)

HOOKS_LOG="/tmp/poc2-hooks.log"
ACTION_LOG="${RUN_BASE}/action.log"
NO_ACTION_FLAG="${RUN_BASE}/no-action.flag"
STOP_ATTEMPTS="${RUN_BASE}/stop-attempts"
: > "${HOOKS_LOG}"
: > "${ACTION_LOG}"
: > "${NO_ACTION_FLAG}"
printf '0\n' > "${STOP_ATTEMPTS}"

# Claude per-cwd session dir: ~/.claude/projects/<encoded worktree>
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
echo " POC #218 run"
echo "   STAMP            : ${STAMP}"
echo "   worktree         : ${WORKTREE}"
echo "   sandbox_dir      : ${SANDBOX_DIR}"
echo "   hooks_log        : ${HOOKS_LOG}"
echo "   action_log       : ${ACTION_LOG}"
echo "   no_action_flag   : ${NO_ACTION_FLAG}"
echo "   stop_attempts    : ${STOP_ATTEMPTS}"
echo "   claude_projects  : ${CLAUDE_PROJECTS_DIR}"
echo "   turns / idle     : ${TURNS} turn(s), idle ${IDLE_SECONDS}s after turn ${IDLE_AFTER_TURN}"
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
    --turns "${TURNS}" \
    --idle-seconds "${IDLE_SECONDS}" \
    --idle-after-turn "${IDLE_AFTER_TURN}"

# Symlink latest run for convenience (gitignored)
ln -snf "${RUN_BASE}" "${SCRIPT_DIR}/.last-run" 2>/dev/null || true
echo ""
echo "[done] artifacts: ${RUN_BASE}"
echo "       driver summary: ${DRIVER_OUT}/summary.json"
echo "       hook log     : ${HOOKS_LOG}"
echo "       pgrep timeline: ${DRIVER_OUT}/pgrep-timeline.log"
