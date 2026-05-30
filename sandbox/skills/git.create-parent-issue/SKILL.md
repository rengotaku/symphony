---
name: git.create-parent-issue
description: "GitHub の親 issue を作成する。本文は .github/ISSUE_TEMPLATE/parent-issue.md テンプレに準拠し、元要望全文は first comment として投稿する（ハイブリッド方式）。"
when_to_use: "親issueにして、親issue作成、parent issue 作って、大きい機能の議論用 issue を立てる、ハイブリッド方式で issue を作る"
---

## User Input

```text
$ARGUMENTS
```

## ハイブリッド方式

- **description（issue 本体）**: 1〜2 行の要約 + Goal + Decision Log + Sub-issues 表（テンプレ準拠）
- **first comment**: 元要望全文（ユーザーが貼ってきた要望テキストをそのまま転記）
- description には「元要望全文: [このコメント](FIRST_COMMENT_URL)」リンクを置き、後から first comment URL に書き換える

これにより issue 一覧で description が膨らまず、要望全文も失われない。

## Outline

1. **Parse arguments**:
   - Format: `<title>` か、より柔軟に元要望テキスト全文を引数で受ける
   - インタラクティブの場合は: タイトル / Goal / 元要望全文 を聞く

2. **Verify GitHub environment**:
   ```bash
   gh auth status
   git config --get remote.origin.url
   ```

3. **Read parent-issue template** (Read tool):
   ```
   .github/ISSUE_TEMPLATE/parent-issue.md
   ```
   このファイルが正の本文構造ソース。YAML frontmatter と HTML コメントは後続ステップで除外する。

4. **Build issue description body**:
   - YAML frontmatter（`---` で囲まれた `name: 親 issue` 等）は除外
   - HTML コメント（`<!-- -->`）は出力に含めない
   - 以下のセクションを埋める:
     - **Status**: `議論中`（新規起票時の固定値）
     - **要約**: 1〜2 行で目的・背景
     - **元要望全文**: `[このコメント](FIRST_COMMENT_URL_HERE)` のまま残す（first comment 投稿後に置換）
     - **Goal**: ユーザー入力から 1〜2 行で
     - **Decision Log**: テンプレの凡例行を含む表（`| 1 | 〇〇をどうするか ... | 案 A を採用 | YYYY-MM-DD |`）をそのまま使う
     - **Sub-issues**: 空のヘッダ表のみ
     - **不明点があれば**: テンプレ通り

5. **Write description body to file** (Write tool):
   - `/tmp/parent-issue-body-$(basename $PWD)-<日付>.md`
   - heredoc 禁止

6. **Create the issue**:
   ```bash
   gh issue create --title "<title>" --body-file /tmp/parent-issue-body-...md
   ```
   出力から新 issue 番号と URL をキャプチャ。

7. **Post first comment（元要望全文）**:
   ```bash
   gh issue comment <new_issue_number> --body-file /tmp/parent-issue-original-request-<日付>.md
   ```
   first comment の URL は通常 `https://github.com/<owner>/<repo>/issues/<num>#issuecomment-<id>`。
   投稿レスポンスから URL を取得:
   ```bash
   gh api repos/{owner}/{repo}/issues/<new_number>/comments --jq '.[0] | .html_url'
   ```

8. **Update description（first comment URL を埋め込む）**:
   - description の `FIRST_COMMENT_URL_HERE` を実際の URL に置換した版を Write で書き出す
   - `gh issue edit <new_number> --body-file /tmp/parent-issue-body-updated-...md` で更新

9. **Output result**:
   - 新 issue 番号と URL
   - first comment URL
   - 「sub-issue を作るときは `/git:create-sub-issue <親番号> <タイトル>`」の案内

## テンプレ参照ポリシー

- **正のソース**: `.github/ISSUE_TEMPLATE/parent-issue.md`（ワーキングディレクトリ相対）
- このファイルが存在しない場合は最小構造で代替（メタ報告は出力しない）:
  ```markdown
  **Status:** 議論中

  元要望全文: [このコメント](FIRST_COMMENT_URL_HERE)

  ## Goal

  <Goal を1〜2 行で>

  ## Decision Log

  | # | 論点 | 決定 | 日付 |
  |---|------|------|------|

  ## Sub-issues

  | # | タイトル | Status |
  |---|---------|--------|
  ```

## Usage Examples

```bash
# タイトルだけ指定して、要望全文と Goal はインタラクティブ
/git:create-parent-issue "feat(web): 実行履歴を Web で可視化"

# 完全インタラクティブ
/git:create-parent-issue
```

## Notes

- description の `FIRST_COMMENT_URL_HERE` は **first comment 投稿後に必ず実 URL に置換**する（2段階更新）
- description には絵文字を Status に付けない（テキストの `議論中` のまま管理）
- Decision Log と Sub-issues は **議論が進むたびユーザー or sub-skill が追記する**ため、起票時は凡例行のみ
- 親 issue は PR では **手動で close**（`Fixes:` ではなく `Refs:` を使う）
