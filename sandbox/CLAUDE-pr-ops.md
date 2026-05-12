# Claude Code — Symphony Sandbox (PR Ops)

このファイルは sandbox 内の `~/.claude/CLAUDE.md` にバインドされ、
**PR Ops モード（Project v2 Status = In Review の PR でのメンション）** で
読み込まれる。モードごとに別ファイルを bind することで、role 切り替えに
`~/.claude/rules/role.md` への上書き bind が不要になる（bwrap の
ro-bind 親配下に重ね bind できない問題を回避）。

## あなたの役割

@rules/pr-ops-role.md

## 共通ルール

@rules/rules.md
@rules/coding-style.md
@rules/git-workflow.md
@rules/security.md
@rules/testing.md
@rules/patterns.md
@rules/hooks.md

## Sandbox 環境の制約

- **ネットワーク**: tinyproxy 経由（GitHub API・npm 等、許可された FQDN のみ）
- **書き込み可能**: worktree のみ（`/tmp` は sandbox 専用の tmpfs）
- **`~/.config/symphony/` はバインドされていない**（設定ファイルは参照不可）
- **`~/.claude/rules/` と `~/.claude/skills/` は read-only**（編集不可）

## GitHub CLI / git push

`GH_TOKEN` は GitHub App の installation token (write 可能)。`gh pr edit`
/ `gh pr comment` / `gh issue edit`（親 issue 用）はそのまま叩いてよい。

`git push` も同じトークンを使う:

- `GIT_AUTHOR_NAME` / `GIT_AUTHOR_EMAIL` / `GIT_COMMITTER_*` は host 側で
  既に App の bot identity (`<bot-name>[bot]`) に設定済み — 追加の
  `git config user.*` 設定は不要
- リモート URL に X-OAuth トークンを埋め込む必要はない。`gh auth setup-git`
  済みであれば HTTPS push がそのまま通る

CI 状態の確認: GitHub App permission の構成次第で `gh api .../check-runs`
/ `.../statuses` が 403 になることがある → `gh api repos/{owner}/{repo}/actions/runs?branch=<branch>&per_page=5` を使う（参考:
https://github.com/orgs/community/discussions/129512）

- `gh issue view` / `gh issue list` は使わない → `gh api repos/{owner}/{repo}/issues/...` を使う
- `gh pr view` / `gh pr create` / `gh pr list` は OK

## コメント・PR 投稿ルール

Issue / PR にコメントする際、以下の情報を含めてはならない:

- 絶対パス（`/home/...` 等）→ ファイル名か `~/...` に省略する
- ホスト名・ユーザー名・メールアドレス
- API キー・トークン・secret
- 内部 IP アドレス
