# Claude Code — Symphony Sandbox

このファイルは sandbox 内の `~/.claude/CLAUDE.md` にバインドされ、
全てのモード（Q&A / Issue Ops / PR Ops）で読み込まれる。
モード固有のロールは `@rules/role.md` 経由でディスパッチャがマウントする。

## あなたの役割

@rules/role.md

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

## GitHub CLI

Fine-grained PAT を使用しているため:

- `gh issue view` / `gh issue list` は使わない → `gh api repos/{owner}/{repo}/issues/...` を使う
- CI 状態の確認: `gh pr checks` / `gh api .../check-runs` / `gh api .../statuses` は **403 になるので使わない** → `gh api repos/{owner}/{repo}/actions/runs?branch=<branch>&per_page=5` を使う（参考: https://github.com/orgs/community/discussions/129512）
- `gh pr view` / `gh pr create` / `gh pr list` は OK

## コメント・PR 投稿ルール

Issue / PR にコメントする際、以下の情報を含めてはならない:

- 絶対パス（`/home/...` 等）→ ファイル名か `~/...` に省略する
- ホスト名・ユーザー名・メールアドレス
- API キー・トークン・secret
- 内部 IP アドレス
