# Status ライフサイクル

Symphony が Projects v2 の Status をいつ・誰が・どう変えるかを 1 か所にまとめたリファレンスです。
新人がこのファイルだけ読めば「どの Status をいつ使うか・誰がどう遷移させるか」を判断できることを目標としています。

> **重要**: issue 本文の `**Status:**` フィールドと Projects v2 の Status は **独立しています**。
> 両者は自動同期しません。詳細は [issue 本文 Status と Projects v2 Status の独立性](#issue-本文-status-と-projects-v2-status-の独立性) を参照してください。

## Status 一覧

| Status | 意味 | bot quota mode | worktree 挙動 |
|--------|------|----------------|---------------|
| `no status` | Projects v2 に追加されたが Status 未設定のまま | `QA`（defensive fallthrough のみ、実運用では到達しない） | dispatcher early-abort。bot は touch しない |
| `Backlog` | 受付済み・着手前（仕様議論中を含む） | `issue_ops` | first mention で auto-create。bot が Issue Ops / Q&A で利用 |
| `Commands` | コマンドボード issue 専用（[#350](https://github.com/rengotaku/symphony/issues/350)） | `issue_ops`（`Backlog` と同様） | `Backlog` と同様 |
| `Ready` | 実装待ちキュー（手動で設定） | N/A（bot trigger なし） | runner が次回ポーリングで拾い `In progress` に遷移させる |
| `In progress` | runner が実装中 | N/A | runner が worktree を使用 |
| `In review` | PR 作成済み・レビュー待ち | `pr_ops` | PR ブランチが worktree に存在。bot が PR Ops / Q&A で利用 |
| `Failed` | 実装前チェックまたは実装中にエラーが発生 | N/A（`/retry` mention を除く） | worktree は残存。`/retry` で `Ready` に戻した後に runner が再利用 |
| `Done` | PR マージ完了（終端） | N/A | worktree は残存するが bot/runner は touch しない |

### bot quota mode について

bot quota mode は `docs/bot.md` の「Per-mode buckets」セクションで定義されています。
3 種類のバケットがあります:

| mode | 対応 Status | 説明 |
|------|------------|------|
| `qa` | `no status`（defensive fallthrough） / `Commands` | 合成イベント・テスト用 fallback。実運用パスでは `no status` には到達しない |
| `issue_ops` | `Backlog` | Issue 本文編集・sub-issue 作成などの Issue Ops |
| `pr_ops` | `In review` | コード編集・commit・push などの PR Ops |

---

## 遷移トリガ表

以下は親 [#706](https://github.com/rengotaku/symphony/issues/706) で確定済みの遷移仕様（11 行）です。
**この表にない遷移は定義されていません。** 行を追加する場合は先に #706 で議論してください。

| # | From | To | 主体 | トリガ |
|---|------|-----|------|--------|
| 1 | (未登録) | `no status` | 人間 | Projects v2 に手動追加（Status 未設定のまま）。bot は touch しない（dispatcher early-abort） |
| 2 | (未登録) | `Backlog` | 人間 | Projects 追加時に Status を `Backlog` に設定 |
| 3 | (未登録) | `Commands` | 人間 | コマンドボード issue を起票（[#350](https://github.com/rengotaku/symphony/issues/350)） |
| 4 | `Backlog` | `Ready` | 人間 | 「実装スタート」判断（commit `3f005ff` で 🚀 自動遷移撤去済み） |
| 5 | `Ready` | `In progress` | Symphony Poller | runner 起動 |
| 6 | `In progress` | `In review` | bot | PR open |
| 7 | `In review` | `Done` | bot | PR merged |
| 8 | `In review` | `Failed` | bot | PR closed without merge |
| 9 | `Failed` | `Backlog` | 人間 | `@symphony /retry` または `@symphony /retry-force`（`auto` / `mention` class failure のみ） |
| 10 | 任意 | `Backlog` | bot | `/clarify` コマンド実行時 |
| 11 | `Done` | (終端) | — | これ以上動かさない |

> 行 #9 の `/retry` は `auto` / `mention` class の failure cause にのみ有効です。
> `infra` class（`runtime_error`, `oauth_refresh` 等）の場合は 😕 が返り、手動で Status を `Ready` に動かす必要があります。
> 詳細は [`docs/bot.md`](bot.md) の「Retry commands」セクションを参照してください。

---

## 運用ルール

### Projects 追加時の基本ルール

- Issue を Projects v2 に追加するときは **`Backlog`** を設定するのが基本です
- コマンドボード issue（bot への指示専用 issue）は **`Commands`** を設定します（[#350](https://github.com/rengotaku/symphony/issues/350) 参照）
- Status を未設定のままにした item は **bot の対象外**になります（dispatcher early-abort）

### `Backlog` から実装を開始するには

1. issue を Projects v2 に追加し、Status を `Backlog` に設定する
2. 必要に応じて `@symphony` で Q&A・仕様議論を行う（Issue Ops モード）
3. 実装の準備ができたら **Status を手動で `Ready` に変更する**
4. Symphony Poller が自動的に `In progress` → `In review` → `Done` と遷移させる

### `Failed` から再試行するには

1. `@symphony /retry` をメンションする（`auto` / `mention` class の失敗のみ有効）
2. `infra` class の失敗（OAuth エラー等）は原因を修正してから、手動で Status を `Ready` に変更する

### `no status` について

Projects v2 の UI では Status を未設定にでき、bot はそのような item を dispatcher early-abort で無視します。
`quotaModeFromStatus("")` は `QuotaModeQA` を返しますが、これは合成イベント・テスト用の defensive path であり、実運用パスでは到達しない設計です。

**`no status` は「撤去予定」ではありません**（親 #706 で明示的に「残す」と確定）。
Projects v2 の仕様上、Status を未設定にした item を「bot 対象外」にする手段として意図的に残されています。

---

## issue 本文 Status と Projects v2 Status の独立性

| 種別 | 値の例 | 管理場所 | 用途 |
|------|--------|----------|------|
| issue 本文 `**Status:**` | `実装待ち` / `実装中` / `実装完了` | issue description | 人間向け進捗メモ |
| Projects v2 Status | `Backlog` / `Ready` / `In review` 等 | Project board のカラム | bot / runner の動作制御 |

両者は **自動同期しません**。「Projects を `Done` に動かしたら issue 本文の `**Status:**` も更新する」という運用ルールは存在しません。それぞれ独立して管理します。

- issue 本文 Status の運用詳細 → [`.github/issue-workflow.md`](../.github/issue-workflow.md)
- bot の動作詳細（quota / worktree / slash commands）→ [`docs/bot.md`](bot.md)
- bot クイックリファレンス → [`docs/bot-quickstart.md`](bot-quickstart.md)
