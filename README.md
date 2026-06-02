# Symphony

Symphony は GitHub Issue/PR のライフサイクルを自動化する AI エージェントシステムです。

## Pool 機能の概要

Symphony は長時間起動する bwrap+claude プロセスをプールして mention 応答を高速化します。
プールキーは `(issue_number, phase)` で、phase は `qa`（Discussion フェーズ）と `review`（In review フェーズ）の 2 種類です。

- **QA pool (wtA + snA)**: Issue が Discussion に遷移した後の最初の `@symphony` mention で lazy warm、Discussion → Ready 遷移時に `ArchiveQAWorktrees` と連動して破棄します。
- **Review pool (wtB + snB)**: PR が生成された後の最初の `@symphony` mention で warm、issue close 時に `DestroyAllForIssue` + `ArchiveReviewWorktrees` で破棄します。
- **impl フェーズは pool 対象外**で、自律実行（1 回スポーン）で処理します。
- mode 切替（qa / issue_ops / pr_ops）を同一 phase 内で検知した際は mention 冒頭に「直前の会話は文脈として参照しない」preamble が付与されます。
- メトリクスは daemon 側の専用リスナー `127.0.0.1:7118/metrics`（`SYMPHONY_METRICS_ADDR` で変更可）で確認できます。Grafana dashboard は `observability/dashboards/pool.json` を参照してください。

詳細は [`observability/README.md`](observability/README.md) を参照してください。

## デプロイメント

systemd を使った常駐方法（ユーザーモード / システムモード）、circuit breaker 設定、`failed` 状態からの復旧手順については [`docs/deployment/systemd.md`](docs/deployment/systemd.md) を参照してください。

## 永続化レイヤ

Symphony は SQLite 2 ファイル（`state.db` / `metrics.db`）と jsonl イベントログのハイブリッド構成を採用しています。
backup / restore / rotation / migration 手順については [`docs/persistence.md`](docs/persistence.md) を参照してください。

## ドキュメント規約

`docs/` 配下の記載方法・更新タイミングは [`docs/styleguide.md`](docs/styleguide.md) を参照してください。
