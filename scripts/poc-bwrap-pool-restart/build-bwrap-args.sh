#!/bin/zsh
# Issue #219 確認 PoC: bwrap arg builder.
#
# #218 の build-bwrap-args.sh と同一内容（mount layout を変えない）。
# 本 PoC は同じサンドボックス上で動かして「--resume 再起動 / /compact 注入
# の挙動」だけを観測することがスコープ。サンドボックス層の差分を作らない
# ため、丸ごとコピーしている。本実装で `internal/runner/sandbox.go` を
# 流用する前提とも整合する。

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

emit --ro-bind "${HOME_DIR}/.local" "${HOME_DIR}/.local"

emit --bind "${POC_WORKTREE}" "${POC_WORKTREE}"

emit --dir "${HOME_DIR}"
emit --dir "${HOME_DIR}/.claude"
emit --ro-bind-try \
    "${HOME_DIR}/.claude/.credentials.json" \
    "${HOME_DIR}/.claude/.credentials.json"

emit --ro-bind "${POC_SANDBOX_DIR}/CLAUDE.md" "${HOME_DIR}/.claude/CLAUDE.md"
emit --ro-bind "${POC_SANDBOX_DIR}/settings.json" "${HOME_DIR}/.claude/settings.json"
emit --ro-bind "${POC_SANDBOX_DIR}/hooks" "${HOME_DIR}/.claude/hooks"
if [[ -d "${POC_SANDBOX_DIR}/rules" ]]; then
    emit --ro-bind "${POC_SANDBOX_DIR}/rules" "${HOME_DIR}/.claude/rules"
fi

emit --bind "${POC_CLAUDE_PROJECTS}" "${POC_CLAUDE_PROJECTS}"

emit --chdir "${POC_WORKTREE}"
emit --clearenv
emit --setenv HOME "${HOME_DIR}"
emit --setenv PATH \
    "${HOME_DIR}/.local/share/mise/shims:${HOME_DIR}/.local/bin:/usr/local/bin:/usr/bin:/bin"

emit --bind "${POC_HOOKS_LOG}" "${POC_HOOKS_LOG}"
emit --setenv SYMPHONY_EVENT_LOG "${POC_HOOKS_LOG}"

emit --bind "${POC_STOP_ATTEMPTS}" "${POC_STOP_ATTEMPTS}"
emit --setenv SYMPHONY_STOP_ATTEMPTS_FILE "${POC_STOP_ATTEMPTS}"
emit --setenv SYMPHONY_STOP_MAX_ATTEMPTS "3"

emit --bind "${POC_ACTION_LOG}" "${POC_ACTION_LOG}"
emit --setenv SYMPHONY_ACTION_LOG "${POC_ACTION_LOG}"

emit --bind "${POC_NO_ACTION_FLAG}" "${POC_NO_ACTION_FLAG}"
emit --setenv SYMPHONY_NO_ACTION_FLAG "${POC_NO_ACTION_FLAG}"
