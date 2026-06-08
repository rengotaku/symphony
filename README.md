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

## Multi-Project 運用

Symphony の daemon は **1 プロセスで複数の GitHub Projects v2 を並行監視**できます。
各 Project は独立したポーラーを持ち、Issue の実行は Project をまたがって並列に走ります。
ただし `max_concurrent_runs` / bot レート制限などの **global state は全 Project で共有**されます（[後述](#global-state-の注意)）。

### 最小設定例（2 Project）

`~/.config/symphony/config.toml` に `[[projects]]` エントリを並べます。

```toml
[[projects]]
project_url     = "https://github.com/orgs/your-org/projects/1"
board_issue_url = "https://github.com/your-org/repo-a/issues/1"
repos           = ["your-org/repo-a"]

[[projects]]
project_url     = "https://github.com/orgs/your-org/projects/2"
board_issue_url = "https://github.com/your-org/repo-b/issues/1"
repos           = ["your-org/repo-b"]

[poller]
interval = "30s"

[symphony]
max_concurrent_runs = 3
```

| フィールド | 必須 | 説明 |
|---|---|---|
| `project_url` | **必須** | GitHub Projects v2 の URL（`https://github.com/orgs/<org>/projects/<N>`） |
| `board_issue_url` | 任意 | Command Board として使う Issue の URL |
| `repos` | 任意 | この Project が対象とするリポジトリ（`owner/repo` 形式の配列）。未設定時は全リポジトリが対象 |

`[poller]` / `[runner]` / `[symphony]` などのセクションは **global** です。`[[projects]]` の外に 1 回だけ書きます。

### Project 数の目安（現実ライン）

以下の値は実測に基づく **目安** であり、最低保証の SLA ではありません。
実際の上限はホストのリソース・GitHub API レート・Issue の密度によって変わります。

| 運用モード | Project 数の目安 | 律速要因 |
|---|---|---|
| PAT 共有（デフォルト設定: `poller.interval=30s` / `bot.interval=60s`） | **〜5 Project** | GitHub API rate limit（Classic PAT は 5,000 req/h） |
| PAT 共有（緩め設定: `poller.interval=60s` / `bot.interval=120s`） | **10〜12 Project** | GitHub API rate limit（間隔を伸ばして緩和） |
| GitHub App per-installation | **10〜15 Project** | CPU / メモリ（App token は installation ごとに独立したレートリミット） |

### SLA 超過時のチューニング指針

Project 数が目安を超えそうな場合、以下の順で調整します。

1. **`poller.interval` を伸ばす** — 既定 `30s` を `60s` 以上にすると API 消費が半減します
2. **`bot.interval` を伸ばす** — 既定 `60s` を `120s` 以上に
3. **GitHub App 化する** — installation token は PAT と独立したレートリミットを持ちます（設定は `install/config.toml` の `[github_app]` セクションを参照）
4. **`max_concurrent_runs` を見直す** — Project 数が増えると同時 Claude プロセス数も増えます。CPU / メモリの余裕に合わせて調整してください（[`docs/symphony.md`](docs/symphony.md) 参照）

### Global State の注意

以下のパラメータは **すべての Project で共有** されます。

| パラメータ | 設定キー | 共有される範囲 |
|---|---|---|
| 同時ディスパッチ上限 | `[symphony] max_concurrent_runs` | 全 Project の Ready→In progress 遷移の合計がこの値で詰まる |
| bot レート制限 | `[bot] max_turns_per_window` / `token_cap_*` | thread × mode ごとのカウンタだが、全 Project の bot 応答がキャップを消費する |

**⚠️ Project A の Issue が大量に Ready になると、他の Project の Issue の実行が遅延します。**
1 つの Project が `max_concurrent_runs` の枠を占拠した場合、他の Project の Issue は次のポーリングサイクルまで待機します。
Project 間で Issue 数の偏りが大きい場合は `max_concurrent_runs` を引き上げるか、Project の分割を検討してください。

### 後方互換と移行手順

**既存の単一 Project 設定はそのまま動きます。**
旧形式（トップレベルに `project_url` / `board_issue_url` を直書き）は自動的に `[[projects]]` 1 エントリとして解釈されます。移行は任意です。

#### 旧形式 → 新形式の対応表

| 旧形式（トップレベルキー） | 新形式（`[[projects]]` エントリ） |
|---|---|
| `project_url = "..."` | `[[projects]]` の `project_url = "..."` |
| `board_issue_url = "..."` | `[[projects]]` の `board_issue_url = "..."` |

#### 移行手順

1. `~/.config/symphony/config.toml` を開く
2. トップレベルの `project_url` / `board_issue_url` を削除する
3. `[[projects]]` セクションを追記する（上記の最小設定例を参照）
4. `symphony daemon` を再起動する

> **注意**: `[[projects]]` と旧形式のキー（`project_url` / `board_issue_url`）を同時に書くと起動時にエラーになります（ambiguous config）。移行時は旧キーを必ず削除してください。

起動コマンドの詳細 → [`docs/1.2-startup-commands.md`](docs/1.2-startup-commands.md)

---

## ドキュメント規約

`docs/` 配下の記載方法・更新タイミングは [`docs/styleguide.md`](docs/styleguide.md) を参照してください。
