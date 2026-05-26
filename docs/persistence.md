# 永続化レイヤ

Symphony はハイブリッド永続化構成（SQLite 2 ファイル + jsonl ログ群）を採用しています。
各層は書き込み特性に合わせて独立しており、backup / rotate / migrate を領域単位で実行できます。

## ファイル構成図

```
~/.config/symphony/
├── state.db                            # bot 状態・detection イベント（高頻度書き込み）
├── metrics.db                          # 実行メトリクス・GitHub API 観測（中頻度書き込み）
└── logs/
    ├── sys-events/
    │   ├── 2026-05-26.jsonl            # 当日（write 中）
    │   ├── 2026-05-20.jsonl            # 0〜30 日: 平文保持
    │   └── 2026-04-01.jsonl.gz         # 31 日〜365 日: gzip 圧縮（366 日〜は削除）
    ├── bot-events/
    │   ├── rengotaku-symphony-366/
    │   │   ├── 2026-05-26.jsonl
    │   │   └── 2026-05-01.jsonl.gz
    │   └── rengotaku-symphony-354/
    │       └── ...
    └── worktree-snapshots/
        ├── 2026-05-26.jsonl            # 5 分ごとに追記
        └── 2026-05-01.jsonl.gz
```

## 各 DB / jsonl カテゴリの責務

### `state.db` — bot 状態

| テーブル | 内容 |
|---|---|
| `bot_threads` | Issue/PR ごとの処理状態（status, worktree_path, etag, token カウント等） |
| `bot_repos` | リポジトリごとの最終 poll 状態 |
| `bot_quota` | thread × mode ごとのターン数・コスト上限管理 |
| `bot_mentions` | @symphony mention の受信・処理状態 |
| `bot_project_items` | GitHub Projects v2 アイテムのキャッシュ |
| `bot_issue_prs` | Issue に紐づく PR 番号のキャッシュ |
| `bot_issue_worktrees` | Issue に紐づく worktree パスのキャッシュ |
| `bot_sessions` | worktree × Claude セッション ID の対応 |
| `bot_sync_proposals` | sync 提案の内容キャッシュ |
| `detection_events` | dedup 制約付き（`UNIQUE(kind, external_id)`）の検出イベント |

bot poller が高頻度で書き込むテーブル群。`metrics.db` と物理ファイルを分けることで、どちらかの長トランザクションが他方の writer をブロックしない。

スキーマ定義: `internal/metrics/store.go` の `stateSchema` 定数を参照。

### `metrics.db` — メトリクス・API 観測

| テーブル | 内容 |
|---|---|
| `metrics` | impl run の実行結果（モデル・トークン数・所要時間・終了ステータス等） |
| `github_api_calls` | `gh` CLI 呼び出しのログ（エンドポイント・所要時間・終了コード等） |
| `github_rate_limits` | GitHub API rate limit の最終観測値 |

impl 完了時・API 呼び出し時など比較的低頻度の書き込み。集計クエリ（`SUM`、`GROUP BY`、相関サブクエリ）で web ダッシュボードが読み出す。

スキーマ定義: `internal/metrics/store.go` の `metricsSchema` 定数を参照。

### `logs/sys-events/` — システムイベントログ

daemon が実行する op（impl 起動・完了・エラー）の時系列ログ。旧 `sys_events` SQLite テーブルから jsonl に移行 (#382)。
各行は `{ts, op, phase, op_id, scope, target_repo, target_number, duration_ms, level, error, attrs}` の JSON オブジェクト。

### `logs/bot-events/<thread>/` — bot イベントログ

Issue/PR（thread_key）ごとの bot アクション履歴。旧 `bot_events` SQLite テーブルから移行。
サブディレクトリ名は thread_key を安全化したもの（例: `rengotaku/symphony#366` → `rengotaku-symphony-366`）。
各行は `{thread_key, event, body, actor, comment_id, at}` の JSON オブジェクト。

`bot_threads.last_event_at` カラムが最終イベント時刻の projection を保持するため、Issues 一覧のソートに jsonl を全 scan する必要はない。

### `logs/worktree-snapshots/` — worktree スナップショット

daemon が 5 分ごとに `~/<workspace>` を走査して書き込む worktree 状態のスナップショット。
「あの worktree はいつ消えたか」「あの時点でブランチは何だったか」などのポストモーテム調査に使う。

## スキーマバージョン管理

`state.db` と `metrics.db` はそれぞれ独立したバージョン履歴を持つ。

- `PRAGMA user_version` に `BinarySchemaVersion`（現在 `12`）を書き込む
- 起動時にバイナリのバージョンが DB より古い場合は `WARN` ログを出力
- ALTER TABLE 系の変更は `botThreadsAlters` スライスに追記していく（冪等: 既にカラムが存在する場合はスキップ）
- 2 DB をまたいだトランザクションは使用しない。整合性が必要な箇所は Go 側でマージする

定数の場所: `internal/metrics/store.go:BinarySchemaVersion`

## jsonl ローテーション設定

### デフォルト動作

| フェーズ | 日数 | 状態 |
|---|---|---|
| 当日 | 0 日目 | `.jsonl`（append 中） |
| 平文保持 | 0〜30 日 | `.jsonl` |
| gzip 圧縮 | 31〜365 日 | `.jsonl.gz` |
| 削除 | 366 日〜 | 削除 |

housekeeping goroutine が daemon 起動時に 1 回 + その後 24 時間ごとに実行される（`internal/persistlog/persistlog.go` の `HousekeeperConfig.Interval` デフォルト）。

### 設定変更

ローテーション日数は現状 **ビルド時に const で固定** されており、環境変数や `config.toml` での動的変更はサポートしていない。値の変更にはコード修正＋リビルドが必要。

定数の場所:

```go
// cmd/daemon.go
const (
    eventlogGzipAfterDays = 30   // この日数を超えたら gzip
    eventlogRetentionDays = 365  // この日数を超えたら削除
)
```

運用上ディスク使用量が問題になるケースが出てきたら env / config による override を後追いで足す（現状は未対応）。

## jsonl × SQLite を結合したい場合の方針

通常の運用では直接結合する必要はない。

**ad-hoc 調査**（postmortem など）では [DuckDB](https://duckdb.org/) が便利:

```sql
-- DuckDB で bot-events jsonl と state.db を突き合わせる例
ATTACH '~/.config/symphony/state.db' AS state (TYPE sqlite, READ_ONLY true);

SELECT
    t.thread_key,
    t.status,
    e.event,
    e.at
FROM state.bot_threads t
JOIN read_ndjson(
    '~/.config/symphony/logs/bot-events/rengotaku-symphony-366/*.jsonl',
    columns = {thread_key: 'VARCHAR', event: 'VARCHAR', at: 'VARCHAR'}
) e ON e.thread_key = t.thread_key
ORDER BY e.at DESC
LIMIT 50;
```

gzip ファイルを含む場合は `zcat *.jsonl.gz | jq ...` でデコードしてから処理する。

**アプリコード内の結合**は禁止。`ListThreadSummaries` のように「SQLite クエリ + Go 側マージ」パターンに揃える（別 DB 間の SQL JOIN は `ATTACH DATABASE` が必要で、テスト・エラーハンドリングが複雑になる）。
