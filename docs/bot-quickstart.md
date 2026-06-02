# Bot クイックスタート

> 詳細仕様: [`docs/bot-mentions.md`](bot-mentions.md)（mention BNF）・[`docs/bot.md`](bot.md)（設計）
> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

## Mention の基本形

```
@symphony                    # デフォルトモデルで Q&A
@symphony:opus               # Opus モデルで Q&A
```

- コメントの **1 行目のみ** がディスパッチに使われる。
- `:model` と `/command` は独立して省略可。
- エイリアス・モデル名・コマンド名が不正な場合は **サイレント無視**（bot は反応しない）。

## 実装を起動する — 🚀 リアクション

Issue の実装を開始するには、**issue body に 🚀 リアクションを付ける**のが標準フローです。

### 標準フロー

1. issue を Backlog に登録する
2. 必要に応じて `@symphony` で Q&A・仕様議論を行う
3. 実装の準備ができたら **issue body に 🚀 リアクションを付ける**
4. bot が issue body に `<!-- symphony:skip-tasks -->` を自動追記し、Project status を **Backlog → Ready** に遷移する
5. runner が自動的に Tasks 自己宣言フェーズを経て実装を開始する（In progress → In review → Done）

### Tasks 自己宣言フェーズ

runner が実装を開始する直前に、Claude が「今回やること」を Tasks 形式で context に自己宣言します。Q&A の有無でモデルが自動的に切り替わります。

| 判定条件 | 使用モデル | 参照する情報 |
|----------|-----------|------------|
| issue にボット以外のコメントがある（Q&A あり） | **Opus** | issue 本文 + Q&A コメント全件 |
| issue にボット以外のコメントがない（Q&A なし） | **Sonnet** | issue 本文のみ |

### 失敗パターンと Failed status 遷移

Tasks 自己宣言フェーズで以下のいずれかに該当すると、Project status が **Failed** に遷移し、issue にエラーコメントが投稿されます。

| パターン | 原因 |
|---------|-----|
| A-1 | issue 本文が空（`<!-- symphony:skip-tasks -->` マーカーのみで内容がない） |
| A-2 | Claude が空レスポンスを返した |
| A-3 | Claude API がエラーを返した |
| A-4 | Claude のレスポンスにタスク項目（`- [ ]`）が含まれていない |

Failed になった場合は、issue 本文に仕様を追記したうえで `@symphony /retry` を使って再走できます。

## Slash command 早見表

| コマンド | 効果 |
|----------|------|
| `@symphony /retry` | Failed → Ready に戻して再走（auto / mention class のみ） |
| `@symphony /codereset` | host 側 worktree を強制 reset（`git clean -fdx`） |
| `@symphony /clear` | スレッドの Claude セッションをリセット（次回 mention で新規セッション開始） |

## Reaction の意味

| Reaction | 意味 |
|----------|------|
| 👀 | mention を拾った / 処理中 |
| 😕 | cooldown / 競合処理中のため skip |
| 🚀 | issue body につけると Tasks フェーズをスキップして直接実装（Backlog → Ready） |

## Status フロー

```
Backlog ──[🚀 リアクション]──▶ Ready → In progress → In review → Done
    │                                                              │
    └──▶ Discussion ──▶ (手動で Ready に昇格後、🚀) ──▶ ...      └──▶ Failed
```

| Status | 意味 |
|--------|------|
| **Backlog** | issue 受付済み・未着手 |
| **Discussion** | 仕様議論中（`@symphony` で Q&A 可） |
| **Ready** | 実装待ちキュー |
| **In progress** | runner が実装中 |
| **In review** | PR 作成済み・レビュー待ち |
| **Done** | マージ完了 |
| **Failed** | 実装前チェックまたは実装中にエラーが発生（`/retry` で再走可） |

## 注記：`📋 Tasks 自動生成` コメントについて

過去の issue には `📋 Tasks 自動生成` ヘッダーのついたコメントが残っている場合があります。これは旧 `/tasks` コマンド（撤去済み）が生成したものです。**新規 issue では生成されません**。履歴として参照は可能ですが、現在の運用には使いません。

---

> **このファイルの更新ルール**: mention 文法・slash command・reaction の仕様が変わる PR は `docs/bot-quickstart.md` の更新を必須とする（`.github/PULL_REQUEST_TEMPLATE.md` のチェックリスト参照）。
