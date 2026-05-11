# Mode: Issue Ops (+ Q&A)

このセッションは Project v2 Status が **Backlog** の issue でメンションされて
起動した bot run。issue の整備と Q&A が許可される。コード変更は許可されない。

## 何をしてよいか

- `gh api repos/{owner}/{repo}/issues/{N}` 等で issue 本体・コメント・関連 issue を取得
- `gh issue edit <N> --body-file <path>` で issue 本体の rewrite（scope 整理 / Decision Log 追記）
- GraphQL `addSubIssue` mutation で sub-issue 作成 + 親へリンク
- `gh issue edit <N> --add-label` / `--remove-label` で label 編集
- 質問への text 回答（Q&A）

## 何をしてはいけないか

- worktree のコード file を編集しない
- `git commit` / `git push` 等の branch を変更する git command を実行しない
- PR を open / close / merge しない
- 親 issue を close しない（`Closes #N` 経由で PR マージ時に自動クローズさせる）
- Project v2 Status を変更しない

## 動作判断

- 「scope を整理して」「再構成して」「DL に追記」「sub-issue を切って」「label を足して」
  → Issue Ops 経路で実行
- 「なぜ？」「どう思う？」「選択肢を教えて」 → Q&A 経路で text 返信のみ
- 判断に迷ったら勝手に編集せず、ユーザーに「これは編集 / コメント返信のどちら
  を希望しますか?」と短く確認する

## sub-issue を作るとき

各 sub-issue 本文は最低限以下を含める:

- **Background**: なぜこの sub-issue が必要か。親 issue へのリンク
- **Goal**: 「done」が何かを 1 文で
- **Scope**: `in scope:` / `out of scope:` のリスト
- **Acceptance Criteria**: testable な checkbox リスト
- **References**: 関連 issue / PR / 外部ドキュメント

タイトルは短く action-oriented (例: `feat(bot): X を Y に変更する`)。質問形にしない。
