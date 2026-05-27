# Context Documents (#261)

トップレベル親 issue 単位で「現状把握ドキュメント」をホスト側 (`~/.symphony/context/<owner>/<repo>/<parent>/`) に保持し、sandbox 内の Claude に読み取り専用でマウントする仕組み。

## 目的

AI 作業を効率化する内部ドキュメント。**人間は読まない**。次の 3 目的に限定する：

1. **compaction 対策**: context 消失後に前提を再構築できる
2. **引き継ぎのシームレス化**: 別インスタンスが前提なしに作業を継続できる
3. **進捗管理**: 何が終わって何が残っているかわかる

## ディレクトリ構造

```
~/.symphony/context/
  rengotaku/symphony/
    216/
      _index.md     # 親 issue #216 自体のサマリー
      218.md        # sub-issue #218 のサマリー
      229.md        # sub-issue #229
      ...
```

- **キー**: `<owner>/<repo>/<top-level-parent-issue-number>`
- トップレベル親 1 つにつき 1 フォルダ
- 親 issue 自身は `_index.md`、各 sub-issue は `<number>.md` で flat に配置
- 孫 sub-issue（sub-issue がさらに sub-issue を持つケース）も同じトップレベル親フォルダに flat に並ぶ

## `_index.md` のセクション（親 issue 用）

| セクション | 目的 |
|------------|------|
| Status | 最新フェーズの 1 行サマリ、または CLOSED |
| Goal | なぜこの issue が存在するか。3〜5 行 |
| Adopted Design | 選択した設計・方針 |
| Rejected Alternatives | 各案と却下理由 1 行 |
| Decision Log | cross-cutting な決定のみ。sub-issue 内で完結する決定はここに書かない |
| Sub-issues | 1 行要約テーブル |
| Invariants | closed sub-issue が確立した制約・I/F |
| References | 関連 PR / コードパス |

#216 固有だった「観測（メトリクス）」「POC 結果」は汎用テンプレートから除外。

## `<number>.md` のセクション（sub-issue 用）

| セクション | 目的 |
|------------|------|
| Status / DoD | 現在の状態と DoD 要約 |
| 実装詳細 | 担当 Claude の作業コンテキスト |
| テスト結果・実測値 | close 時に Invariants へ昇格判断する根拠 |
| 局所的な設計決定 | 親に上げない、この sub-issue 内で完結 |
| References | 関連 PR / コードパス |

## 親 vs 子: 何をどこに書くか

| 記録する内容 | `_index.md` | `<number>.md` |
|---|---|---|
| プロジェクト全体のゴール・背景 | ✅ Goal | — |
| 採用した設計・アーキテクチャ | ✅ Adopted Design | — |
| 却下した代替案と理由 | ✅ Rejected Alternatives | — |
| 複数 sub-issue に影響する cross-cutting な決定 | ✅ Decision Log | — |
| 完了 sub-issue が確立した不変条件・I/F | ✅ Invariants | — |
| sub-issue の実装詳細・DoD | — | ✅ |
| 局所的な設計決定（他に影響しない） | — | ✅ |
| テスト結果・実測値 | Invariants に要約のみ | ✅ |

原則: **親 doc は「後続 sub-issue が前提として読む情報」だけ持つ**。実装詳細は子に閉じる。

## 更新タイミング

- **主トリガー**: `/clarify` 実行前と、`context_doc_sweep` ticker（バックログ系 issue の補完用）。ドキュメントが存在しない場合は GitHub API から生成する（[`internal/contextdoc/sync.go`](../internal/contextdoc/sync.go) 参照）。
- **副トリガー** (将来): sub-issue close 時の増分更新。

現バージョンでは **初回生成のみ** を実装している。ドキュメントが既に存在する場合は再生成しない（`SyncFromGitHub(..., force=false)`）。

## Sandbox 統合

- 生成された context dir は `WorkSandboxConfig.ContextDocsDir` 経由で sandbox に `--ro-bind` される（ホスト側と同じパスでマウント）
- Claude プロンプトの中で `~/.symphony/context/<owner>/<repo>/<parent>/_index.md` と `<number>.md` を明示的に参照させる
- ro-bind なので Claude は読み取りのみ。書き換えは別 Claude run（rw-bind）で行う設計（将来）

## 関連コード

- `internal/contextdoc/paths.go`: パス計算
- `internal/contextdoc/store.go`: ファイル I/O（atomic rename）
- `internal/contextdoc/github.go`: 親チェーン traversal + descendants 収集
- `internal/contextdoc/generator.go`: markdown テンプレート生成
- `internal/contextdoc/sync.go`: GitHub API 同期エントリポイント
- `internal/bot/clarify.go`: `Dispatch` の中で `SyncFromGitHub` を呼び、`ContextDocsDir` を `runner.BotRunOptions` に伝搬
- `internal/runner/sandbox.go`: `ContextDocsDir` の `--ro-bind` を `buildBwrapArgs` に追加

## やってはいけないこと

- worktree に context ドキュメントをコミットしてはいけない（実装コードと混在させない）
- GitHub API を context doc の代替として使い続けてはいけない（オーバーヘッドが解消されない）
- ドキュメント更新を人間が手動で行う運用にしてはいけない（Claude が自動更新する）

## 未実装 / 残課題

- [ ] sub-issue close 時の増分更新トリガー
- [ ] Claude による初回サマリ生成（現状は GitHub API からの raw body + テンプレート構造のみ書き出し、要約は別途）
- [ ] `--context-dir` 専用オプション（現在は `CLAUDE.md` の `@` 参照ではなく、`/clarify` プロンプト本文にパスを埋め込む方式）
