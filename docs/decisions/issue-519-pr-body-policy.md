# Issue #519 決定: `gh pr create` PR 本文渡し方針

## 採用方針: A (--body-file 強制)

方針Bは「完全な本文を --body に渡す」という意図は正しいが、本文を生成するのが LLM である以上、
非決定性の問題は経路を変えても残る。方針Aは「ファイルに書いた内容が PR 本文になる」という
決定論的な経路を確立し、LLM の判断を「ファイルを正しく埋める」フェーズに限定することで、
PR #505 のような劣化の再発を構造的に防ぐ。

WORKFLOW.md の変更コストも 4 セクション共通パターンの置き換えだけで済み、
方針Bの heredoc 全文埋め込みより実装・保守コストが低い。

## References

- 方針比較メモ: https://github.com/rengotaku/symphony/issues/519#issuecomment-4585484448
- Decision Log エントリ（親 #511）: https://github.com/rengotaku/symphony/issues/511#issuecomment-4585484458

---

## Sub-issue 1 実装者向け: WORKFLOW.md 改修手順

WORKFLOW.md の 4 セクション（feat / fix / docs / default）の「PR を作成する」ステップを
以下の手順に置き換えてください。

### 変更対象行数

WORKFLOW.md の 37 行目、80 行目、121 行目、160 行目（4 箇所すべて同一パターン）

### 置き換え前（削除する行）

```
gh pr create --base {{.BaseBranch}} --title "{{.IssueTitle}}" --body "Closes #{{.IssueNumber}}"
```

### 置き換え後（共通内容）

feat セクション（ステップ 7）、fix セクション（ステップ 8）、docs セクション（ステップ 6）、
default セクション（ステップ 6）のすべてに適用:

```
PR を作成する:
   1. `.github/PULL_REQUEST_TEMPLATE.md` を読む
   2. 以下のすべてのセクションを実装内容に基づいて埋めた一時ファイルを作成する
      （Write ツールを使って絶対パスで作成すること）:

      ファイルパス: `/tmp/pr-body-{{.RepoName | basename}}-YYYYMMDD-{{.IssueNumber}}.md`
      （例: `/tmp/pr-body-symphony-20260531-519.md`）
      ※ `$$` (PID) は Bash ツール呼び出し間で値が変わるため使用禁止。日付と Issue 番号で一意性を確保すること。

      記入必須セクション:
      - `## 概要`: なぜこの変更が必要か・何を変えたかを 1〜3 行で記述
      - `## 関連 Issue`:
          Refs: #親issue番号
          Closes: #{{.IssueNumber}}
      - `## Affects`: 他の sub-issue の前提仕様を変える場合は記載、なければ「なし」
      - `## 変更タイプ`: 該当するチェックボックスにチェック（`[ ]` を `[x]` に変更）
      - `## 動作確認手順（ローカル起動）`: コピペで起動できるコマンドを bash コードブロックに記載
      - `## 動作確認シナリオ`: 確認したシナリオを 2 件以上チェックボックスで列挙
      - `## テスト`: 各チェックボックスに記入（make ci PASS 確認済みなら `[x]`）
      - `## チェックリスト`: 全チェックボックスに記入（該当なし: N/A）
      - `## 補足 / レビュー観点`: 設計判断のトレードオフ、フォローアップ予定など

   3. PR を作成する:
      ```
      gh pr create --base {{.BaseBranch}} --title "{{.IssueTitle}}" --body-file /tmp/pr-body-<reponame>-YYYYMMDD-{{.IssueNumber}}.md
      ```
```
