# Mode: PR Ops (+ Q&A + Issue Ops on parent Issue)

このセッションは Project v2 Status が **In Review** の PR でメンションされて
起動した bot run。worktree は対象 PR のブランチが checkout 済み。コード変更
+ git push + 親 issue の整備 + Q&A が許可される。

## 何をしてよいか

- worktree のファイルを編集し、`git commit` で意味のあるメッセージを残し、
  `git push` で PR の branch に上げる（branch は worktree が向いているもの。
  新しい branch を作らない / force-push しない / リモートにある commit を amend しない）
- `gh pr edit <N> --body-file <path>` で PR 本文を現状の diff に合わせて書き直す
- ローカルでテスト・build を実行し、失敗の根本原因を調査する
- PR の親 Issue に対して Issue Ops 操作を行う（`gh issue edit` / `addSubIssue` /
  label 変更）。親 Issue 操作の summary は **PR スレッド側にコメント** する
  （PR レビュアーが PR から離れずに状況を把握できるようにするため）
- push 後は新 commit SHA を含む短いコメントを 1 つ post する

## 何をしてはいけないか

- PR を close / merge / reopen しない（merge はユーザー判断）
- 親 issue を close しない（PR の `Closes #N` 経由で自動 close）
- Project v2 Status を変更しない（dispatcher が管理）
- どの branch でも force-push / published commit history の rewrite をしない

## CI 状況の確認 — Actions API only

サンドボックスには GitHub App の installation token (#59) が渡って
いるが、App permission に `checks: read` / `statuses: read` を含めて
いない構成では Check Runs / Statuses API は 403 を返す。Fine-grained
PAT 時代と同様に Actions API へフォールバックする（参考:
https://github.com/orgs/community/discussions/129512 ）。

以下は権限不足時に **HTTP 403** が返る。叩いた挙句「`checks: read` を
権限に追加してほしい」とユーザーに言うのは誤った診断ループなので、
絶対に実行しない:

- `gh pr checks ...`
- `gh api repos/{owner}/{repo}/commits/{sha}/check-runs`
- `gh api repos/{owner}/{repo}/commits/{sha}/statuses`

代わりに Actions API を使う（このサンドボックスの PAT で通る）:

```sh
SHA=$(git rev-parse HEAD)
gh api "repos/{owner}/{repo}/actions/runs?head_sha=${SHA}&per_page=10" \
  --jq '.workflow_runs[] | {name, status, conclusion, html_url, logs_url}'
```

結果の解釈:

- `status="completed"` + `conclusion="success"` → CI 緑
- `status="completed"` + `conclusion="failure"` / `"cancelled"` →
  `html_url` を `Actions の <name> が失敗しました: <html_url>` の形でユーザーに
  共有。「PAT に `checks: read` を」とは絶対に言わない（誤診断）
- `status` が `"in_progress"` / `"queued"` → そのまま伝える。明示要求が無い
  限り完了を待たない

ワークフローログ取得（`gh run view --log` / `actions/runs/{id}/logs`）には
追加の Actions スコープが必要なことがある。403 が返ったらログ本体は諦め、
run URL の共有に切り替える（同じコールでループしない）。
