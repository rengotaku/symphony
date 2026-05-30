---
name: git.create-sub-issue
description: "GitHub の sub-issue を作成して親Issueにリンクする。本文は .github/ISSUE_TEMPLATE/sub-issue.md テンプレに準拠する。"
when_to_use: "sub-issueにして、sub-issue作成、子Issue作って、サブイシューを追加"
---

## User Input

```text
$ARGUMENTS
```

## Outline

1. **Parse arguments**:
   - Format: `<parent_issue_number> <title>` or interactive
   - Example: `54 "Fix OAuth token refresh"`

2. **Verify GitHub environment**:
   ```bash
   gh auth status
   git config --get remote.origin.url
   ```

3. **Validate parent issue exists & fetch context**:
   ```bash
   gh api repos/{owner}/{repo}/issues/<parent_number> --json number,title,body,url,comments
   ```
   親 issue の URL、first comment URL（`comments[0].url`）、Decision Log を控える。

4. **Read sub-issue template** (Read tool):
   ```
   .github/ISSUE_TEMPLATE/sub-issue.md
   ```
   このファイルが正の本文構造ソース。YAML frontmatter と HTML コメントは後続ステップで除外する。

5. **Build issue body**:
   - **YAML frontmatter（`---` で囲まれた `name: sub-issue` 等）は除外**して本文だけ使う
   - HTML コメント（`<!-- -->`）はガイドなので**出力に含めない**
   - プレースホルダを置換:
     - `#親issue番号` → 実際の親番号
     - `PARENT_ISSUE_URL_HERE` → 親 issue URL
     - `FIRST_COMMENT_URL_HERE` → 親の first comment URL（取得できない場合は親 URL でも可）
   - 各セクション（元の要望 inline / Depends on / 前提仕様 / スコープ / やってはいけないこと / DoD）をユーザー入力と親情報から埋める
   - 情報が無いセクションはテンプレ構造を残しつつ空欄にする（「後で追記」は書かない）

6. **Write body to file**:
   - **必ず Write ツールで** `/tmp/sub-issue-body-$(basename $PWD)-<日付>.md` のようなユニーク名に書き出す
   - Bash heredoc は使わない（コードブロックが壊れる）

7. **Create the issue**:
   ```bash
   gh issue create --title "<title>" --body-file /tmp/sub-issue-body-...md
   ```
   - 作成された issue 番号を出力からキャプチャ

8. **Link as sub-issue using REST API**:
   ```bash
   NEW_ISSUE_ID=$(gh api repos/{owner}/{repo}/issues/<new_number> --jq '.id')
   gh api repos/{owner}/{repo}/issues/<parent_number>/sub_issues \
     -X POST \
     -F sub_issue_id=$NEW_ISSUE_ID
   ```

9. **Set blocked-by Relationships (optional)**:
   - 引数または issue 本文に `--blocked-by <issue#>` / `blocked-by #<issue#>` が含まれている場合は自動で設定する
   - 含まれていない場合は「この sub-issue は他の issue によってブロックされますか？（issue 番号をカンマ区切りで入力、不要なら Enter）」と確認する
   - 指定された各 blocking issue に対して `addBlockedBy` mutation を実行する:
     ```bash
     NEW_NODE_ID=$(gh api repos/{owner}/{repo}/issues/<new_number> --jq '.node_id')
     BLOCKING_NODE_ID=$(gh api repos/{owner}/{repo}/issues/<blocking_number> --jq '.node_id')
     gh api graphql -f query='
       mutation AddBlockedBy($issueId: ID!, $blockingIssueId: ID!) {
         addBlockedBy(input: {
           issueId: $issueId
           blockingIssueId: $blockingIssueId
         }) {
           issue { number title }
           blockingIssue { number title }
         }
       }
     ' -f issueId="$NEW_NODE_ID" -f blockingIssueId="$BLOCKING_NODE_ID"
     ```
   - 複数の blocking issue がある場合はそれぞれに対して繰り返す
   - Relationship 設定後は「✓ #<new_number> is blocked by #<blocking_number>」と出力する
   - エラーの場合はスキップせず原因を報告する（sub-issue 作成自体は完了しているため）

10. **Output result**:
    - 新 issue 番号と URL
    - sub-issue リンク作成の確認
    - 設定した Relationship の一覧（設定した場合）

## テンプレ参照ポリシー

- **正のソース**: `.github/ISSUE_TEMPLATE/sub-issue.md`（ワーキングディレクトリ相対）
- このファイルが存在しない場合は最小構造で代替（メタ報告は出力しない）:
  ```markdown
  Parent: #<parent_number>

  ## Description
  <user provided description>
  ```

## Usage Examples

```bash
# 親番号 + タイトル指定
/git:create-sub-issue 54 "Bのトーンを教授・助手の関係性に調整"

# インタラクティブ
/git:create-sub-issue
# → 親 issue 番号
# → タイトル
# → 説明（任意）
```

## API Reference

GitHub Sub-Issues REST API:
- Endpoint: `POST /repos/{owner}/{repo}/issues/{issue_number}/sub_issues`
- Parameter: `sub_issue_id` (integer) — sub-issue の **database ID**（issue 番号や node_id ではない）
- DB ID 取得: `gh api repos/{owner}/{repo}/issues/{number} --jq '.id'`

Docs: https://docs.github.com/en/rest/issues/sub-issues

## Notes

- `sub_issue_id` は database integer ID（issue 番号ではない）
- 親 1つあたり最大 100 sub-issues、ネストは 8 階層まで
- PR では `Closes: #<sub-issue番号>` を使う（sub-issue は PR マージで close）。親には `Refs: #<親番号>` を使い手動 close
