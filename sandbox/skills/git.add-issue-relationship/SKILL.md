---
name: git.add-issue-relationship
description: "GitHub Issue に Relationships（blocked by / blocks 等）を追加または削除する。addBlockedBy / removeBlockedBy GraphQL mutation を使用する。"
when_to_use: "issueの依存関係を設定、blocked byを設定、blocksを設定、Relationshipsを追加、ブロック関係を設定、依存関係追加、blocked-by追加"
---

## User Input

```text
$ARGUMENTS
```

## Outline

1. **Parse arguments**:
   - Format A: `<issue_number> blocked-by <blocking_issue_number>` → issue が blocking_issue によってブロックされる
   - Format B: `<issue_number> blocks <blocked_issue_number>` → issue が blocked_issue をブロックする
   - Format C: `<issue_number> remove-blocked-by <blocking_issue_number>` → blocked by 関係を削除する
   - Format D: `--add blocked-by <issue_number> <blocking_issue_number>` など柔軟な形式も許容
   - 引数が不足・不明な場合はインタラクティブに確認:
     1. 対象 issue 番号
     2. 関係の種類（blocked-by / blocks）
     3. 相手 issue 番号

2. **Verify GitHub environment**:
   ```bash
   gh auth status
   REPO=$(git config --get remote.origin.url | sed 's|.*github.com[:/]||;s|\.git$||')
   # または
   REPO=$(gh repo view --json nameWithOwner --jq '.nameWithOwner')
   ```

3. **Validate both issues exist**:
   ```bash
   gh api repos/{owner}/{repo}/issues/<issue_number> --jq '.number,.title'
   gh api repos/{owner}/{repo}/issues/<blocking_issue_number> --jq '.number,.title'
   ```
   どちらかが存在しない場合はエラーを報告して終了する。

4. **Get node IDs for both issues**:
   ```bash
   ISSUE_NODE_ID=$(gh api repos/{owner}/{repo}/issues/<issue_number> --jq '.node_id')
   BLOCKING_NODE_ID=$(gh api repos/{owner}/{repo}/issues/<blocking_issue_number> --jq '.node_id')
   ```

5. **Add or remove the relationship via GraphQL**:

   **"X is blocked by Y" を追加する場合** (`blocked-by` / 対象 X, ブロッカー Y):
   ```bash
   gh api graphql -f query='
     mutation AddBlockedBy($issueId: ID!, $blockingIssueId: ID!) {
       addBlockedBy(input: {
         issueId: $issueId
         blockingIssueId: $blockingIssueId
       }) {
         issue {
           number
           title
         }
         blockingIssue {
           number
           title
         }
       }
     }
   ' -f issueId="$ISSUE_NODE_ID" -f blockingIssueId="$BLOCKING_NODE_ID"
   ```

   **"X blocks Y" を追加する場合** (`blocks` / 対象 X, ブロック先 Y):
   - "X blocks Y" = "Y is blocked by X" なので issueId と blockingIssueId を入れ替えて呼ぶ:
   ```bash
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
   ' -f issueId="$BLOCKED_NODE_ID" -f blockingIssueId="$ISSUE_NODE_ID"
   ```

   **"blocked by" 関係を削除する場合** (`remove-blocked-by`):
   ```bash
   gh api graphql -f query='
     mutation RemoveBlockedBy($issueId: ID!, $blockingIssueId: ID!) {
       removeBlockedBy(input: {
         issueId: $issueId
         blockingIssueId: $blockingIssueId
       }) {
         issue { number title }
         blockingIssue { number title }
       }
     }
   ' -f issueId="$ISSUE_NODE_ID" -f blockingIssueId="$BLOCKING_NODE_ID"
   ```

6. **Output result**:
   - 成功: 設定された Relationship の概要を表示
     ```
     ✓ Relationship set:
       Issue #<issue_number> (<title>) is blocked by #<blocking_number> (<blocking_title>)
       URL: https://github.com/<owner>/<repo>/issues/<issue_number>
     ```
   - エラー: mutation のエラーメッセージを表示し、想定される原因（権限不足・issue が PR である等）を案内する

## API Reference

GitHub GraphQL mutations used:

- **`addBlockedBy`**: `issueId` の issue が `blockingIssueId` の issue によってブロックされることを示す Relationship を追加する
  - `issueId: ID!` — ブロックされる issue の node_id
  - `blockingIssueId: ID!` — ブロックする issue の node_id
- **`removeBlockedBy`**: `addBlockedBy` で設定した Relationship を削除する（同じパラメータ）

## Usage Examples

```bash
# Issue #54 は Issue #50 によってブロックされる（#54 blocked by #50）
/git:add-issue-relationship 54 blocked-by 50

# Issue #50 が Issue #54 をブロックする（#50 blocks #54）
/git:add-issue-relationship 50 blocks 54

# blocked-by 関係を削除する
/git:add-issue-relationship 54 remove-blocked-by 50

# インタラクティブ
/git:add-issue-relationship
```

## Notes

- `addBlockedBy` は GraphQL mutation で、`gh api graphql` 経由で実行する
- PR の node_id は Issue とは異なる型なので、対象が PR の場合は失敗する（Issues のみ対応）
- 同じ関係を重複して追加しようとした場合、GitHub API はエラーを返す（冪等でない）
- sandbox の GH_TOKEN（GitHub App installation token）に `addBlockedBy` mutation の権限が必要
