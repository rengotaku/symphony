#!/bin/zsh
# Issue #218 POC bwrap arg builder.
#
# `internal/runner/sandbox.go::buildBwrapArgs` のサンドボックス層を、
# POC 用の synthetic worktree 向けに移植する。本実装の sandbox.go と
# 同じ mount layout を維持することで「素の claude プロセスを Python
# から駆動しただけ」（親 #216）との差分（worktree mount + Symphony
# hooks）を含んだ動作を観測するのが目的（#218 スコープ）。
#
# 環境変数:
#   POC_WORKTREE          synthetic worktree path (rw-bind 対象)
#   POC_HOOKS_LOG         hook log (SYMPHONY_EVENT_LOG, rw-bind)
#   POC_ACTION_LOG        action log (SYMPHONY_ACTION_LOG, rw-bind)
#   POC_NO_ACTION_FLAG    no-action flag (SYMPHONY_NO_ACTION_FLAG, rw-bind)
#   POC_STOP_ATTEMPTS     stop-ci-check カウンタ (SYMPHONY_STOP_ATTEMPTS_FILE, rw-bind)
#   POC_SANDBOX_DIR       sandbox/ ディレクトリ (settings.json / hooks / rules / CLAUDE.md の元)
#   POC_CLAUDE_PROJECTS   ~/.claude/projects/<cwd-hash> （事前作成）
#
# 出力: 改行区切りの bwrap arg を stdout に書き出す。
# driver.py が --bwrap-args-file で受け取る前提。

set -eu

: "${POC_WORKTREE:?missing}"
: "${POC_HOOKS_LOG:?missing}"
: "${POC_ACTION_LOG:?missing}"
: "${POC_NO_ACTION_FLAG:?missing}"
: "${POC_STOP_ATTEMPTS:?missing}"
: "${POC_SANDBOX_DIR:?missing}"
: "${POC_CLAUDE_PROJECTS:?missing}"

HOME_DIR="${HOME}"

emit() {
    for arg in "$@"; do
        printf '%s\n' "$arg"
    done
}

# --- Core OS ----------------------------------------------------------
emit --unshare-all --share-net
emit --ro-bind /usr /usr
emit --symlink usr/bin /bin
emit --symlink usr/lib /lib
emit --symlink usr/lib64 /lib64
emit --symlink usr/sbin /sbin
emit --proc /proc --dev /dev --tmpfs /tmp
emit --ro-bind /etc/ssl /etc/ssl
emit --ro-bind-try /etc/resolv.conf /etc/resolv.conf
emit --ro-bind-try /etc/passwd /etc/passwd
emit --ro-bind-try /etc/group /etc/group

# --- claude binary via ~/.local --------------------------------------
emit --ro-bind "${HOME_DIR}/.local" "${HOME_DIR}/.local"

# --- worktree (rw) ---------------------------------------------------
emit --bind "${POC_WORKTREE}" "${POC_WORKTREE}"

# --- home + ~/.claude -------------------------------------------------
emit --dir "${HOME_DIR}"
emit --dir "${HOME_DIR}/.claude"
emit --ro-bind-try \
    "${HOME_DIR}/.claude/.credentials.json" \
    "${HOME_DIR}/.claude/.credentials.json"

# --- sandbox-specific config -----------------------------------------
emit --ro-bind "${POC_SANDBOX_DIR}/CLAUDE.md" "${HOME_DIR}/.claude/CLAUDE.md"
emit --ro-bind "${POC_SANDBOX_DIR}/settings.json" "${HOME_DIR}/.claude/settings.json"
emit --ro-bind "${POC_SANDBOX_DIR}/hooks" "${HOME_DIR}/.claude/hooks"
if [[ -d "${POC_SANDBOX_DIR}/rules" ]]; then
    emit --ro-bind "${POC_SANDBOX_DIR}/rules" "${HOME_DIR}/.claude/rules"
fi

# --- Claude per-cwd session dir --------------------------------------
emit --bind "${POC_CLAUDE_PROJECTS}" "${POC_CLAUDE_PROJECTS}"

# --- chdir + clean env ------------------------------------------------
emit --chdir "${POC_WORKTREE}"
emit --clearenv
emit --setenv HOME "${HOME_DIR}"
emit --setenv PATH \
    "${HOME_DIR}/.local/share/mise/shims:${HOME_DIR}/.local/bin:/usr/local/bin:/usr/bin:/bin"

# --- Symphony-specific env + rw-bind ---------------------------------
emit --bind "${POC_HOOKS_LOG}" "${POC_HOOKS_LOG}"
emit --setenv SYMPHONY_EVENT_LOG "${POC_HOOKS_LOG}"

emit --bind "${POC_STOP_ATTEMPTS}" "${POC_STOP_ATTEMPTS}"
emit --setenv SYMPHONY_STOP_ATTEMPTS_FILE "${POC_STOP_ATTEMPTS}"
emit --setenv SYMPHONY_STOP_MAX_ATTEMPTS "3"

emit --bind "${POC_ACTION_LOG}" "${POC_ACTION_LOG}"
emit --setenv SYMPHONY_ACTION_LOG "${POC_ACTION_LOG}"

emit --bind "${POC_NO_ACTION_FLAG}" "${POC_NO_ACTION_FLAG}"
emit --setenv SYMPHONY_NO_ACTION_FLAG "${POC_NO_ACTION_FLAG}"
