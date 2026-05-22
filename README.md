# Symphony

GitHub Issue / PR の mention 駆動で Claude エージェントを bwrap sandbox 内で実行する AI コーディングアシスタント。詳細は [`docs/`](docs/) 配下の各ドキュメント (`bot.md`, `runner.md`, `worktree.md` ほか) を参照。

## Pool 機能の概要

mention レイテンシ削減のため、`(issue_number, phase)` (`phase` ∈ `qa` / `review`) をキーに **bwrap + claude プロセスを pre-warm** する pool を `internal/runner/pool` に持つ。

- **QA pool**: 初回 mention で lazy warm し、Discussion → Ready 遷移で `internal/worktree.ArchiveQAWorktrees` と同期して destroy
- **Review pool**: In review 移行後の初回 PR mention で warm し、issue close で `DestroyAllForIssue` (＋`ArchiveReviewWorktrees`)
- impl phase は pool 対象外 (autonomous 一発実行)
- 同一 phase 内で mode 切替 (qa / issue_ops / pr_ops) を検知すると、mention 冒頭に「これは独立タスク。直前の会話は文脈として参照しない」preamble を挿入
- 観測メトリクスは daemon 側 `127.0.0.1:7118/metrics` (`SYMPHONY_METRICS_ADDR` で上書き可) で hit / miss / restart / token usage / latency を Prometheus 形式で expose
- Grafana dashboard: [`observability/dashboards/pool.json`](observability/dashboards/pool.json)

仕様確定の経緯と Decision Log は parent issue [#216](https://github.com/rengotaku/symphony/issues/216) を参照。
