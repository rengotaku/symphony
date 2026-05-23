# Bot クイックスタート

> 詳細仕様: [`docs/bot-mentions.md`](bot-mentions.md)（mention BNF）・[`docs/bot.md`](bot.md)（設計）

## Mention の基本形

```
@symphony                    # デフォルトモデルで Q&A
@symphony:opus               # Opus モデルで Q&A
@symphony /sync              # slash command（デフォルトモデル）
@symphony:opus /sync         # slash command（Opus モデル）
```

- コメントの **1 行目のみ** がディスパッチに使われる。
- `:model` と `/command` は独立して省略可。
- エイリアス・モデル名・コマンド名が不正な場合は **サイレント無視**（bot は反応しない）。

## slash command 早見表

| コマンド | 効果 |
|----------|------|
| `@symphony /sync` | 議論をもとに issue 本文への更新提案を生成 |
| `@symphony /sync approve all` | 提案をすべて採用 |
| `@symphony /sync approve 1,3` | 指定番号の提案のみ採用 |
| `@symphony /sync reject all` | 提案をすべて却下 |
| `@symphony /tasks` | 議論を実装粒度の Tasks に分解して生成 |
| `@symphony /retry` | Failed → Ready に戻して再走（auto / mention class のみ） |
| `@symphony /codereset` | host 側 worktree を強制 reset（`git clean -fdx`） |

## Reaction の意味

| Reaction | 意味 |
|----------|------|
| 👀 | mention を拾った / 処理中 |
| 😕 | cooldown / 競合処理中のため skip |
| 🚀 | issue body につけると Tasks フェーズをスキップして直接実装（Backlog → Ready） |

## Status フロー

```
Backlog → Discussion → Tasks → Ready → In progress → In review → Done
```

- **Backlog**: issue 受付済み・未着手
- **Discussion**: 仕様議論中（`@symphony` で Q&A 可）
- **Tasks**: 実装タスク列挙済み（`/sync` / `/tasks` で更新）
- **Ready**: 実装待ちキュー
- **In progress**: runner が実装中
- **In review**: PR 作成済み・レビュー待ち
- **Done**: マージ完了

---

> **このファイルの更新ルール**: mention 文法・slash command・reaction の仕様が変わる PR は `docs/bot-quickstart.md` の更新を必須とする（`.github/PULL_REQUEST_TEMPLATE.md` のチェックリスト参照）。
