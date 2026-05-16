# Runner Auto Retry

Symphony の runner は flow run が **Failed** に落ちたあと、cause の種類に応じて自動またはメンション経由でリトライを行います。

## Cause × Policy Class 表

| cause | class | 備考 |
|---|---|---|
| `heartbeat_killed` | **auto** | cooldown 45s (finishedAt 起点) |
| `rate_limit_exceeded` | **auto** | `RateLimitResetAt + 10s` 以降に発火 |
| `context_fetch` | **auto** | cooldown 45s |
| `timeout` | mention-required | 手動での Ready 遷移が必要 |
| `no_pr_created` | mention-required | 再走時に commit 忘れ防止 prepend を挿入 |
| `worktree` | mention-required | |
| `worktree_ensure_clone` | mention-required | |
| `runtime_error` | infra-failure | silent skip (sub B で 😕 reaction 追加) |
| `prompt_render` | infra-failure | |
| `oauth_refresh` | infra-failure | |
| `install_token` | infra-failure | |
| `proxy` | infra-failure | |
| `setup_log_dir` | infra-failure | |
| (unknown) | infra-failure | fail-safe デフォルト |

## Cap デフォルト値と `config.toml` 上書き例

```toml
[runner.retry]
max_attempts   = 2     # 1 item あたりの最大試行回数
window_secs    = 86400 # sliding window 幅（秒）= 24h
max_per_window = 4     # window 内の最大試行回数
```

環境変数でも上書き可能:

```sh
SYMPHONY_RUNNER_RETRY_MAX_ATTEMPTS=3
SYMPHONY_RUNNER_RETRY_WINDOW_SECS=43200
SYMPHONY_RUNNER_RETRY_MAX_PER_WINDOW=6
```

## `RateLimitResetAt` の意味と参照経路

`rate_limit_exceeded` で失敗したとき、claude SDK が返す `rate_limit_event` の `resetsAt` (Unix 秒) を `metrics.RunRecord.RateLimitResetAt` に保存します。

スケジューラは DB からこの値を読み出し、`time.Unix(RateLimitResetAt, 0) + 10s` を `NextRetryAt` として計算します。これにより **API が実際にリセットされるまで** Status 遷移を遅延させます。

`RateLimitResetAt == 0` の場合（rate_limit 以外の cause）は固定 cooldown にフォールバックします。

## `no_pr_created` re-prompt 挿入の挙動

直前 run の cause が `no_pr_created` かつ `attempt >= 2` のとき、runner は prompt 先頭に以下の文を挿入します:

```
前回の run では commit 忘れまたは PR 未作成で失敗しています。必ず `git commit` の後に `gh pr create` を実行してください。
```

この prepend は **`no_pr_created` cause のときだけ** 挿入されます。`timeout` retry などには適用されません。

## ポーラーの挙動

1. 各 poll サイクルで `StatusFailed` の item も取得する
2. `retry.Scheduler.DecideRetry()` で auto class かどうかを判定
3. 条件を満たした item のみ `StatusReady` に遷移（poller が次のサイクルで dispatch）
4. Runner を dispatch する際に `RunOptions{Attempt, PrevCause}` を渡す

`InProgress` への遷移は既存の `poll()` loop（Ready → InProgress）がそのまま処理します。

## metrics カラム

| カラム | 型 | 説明 |
|---|---|---|
| `cause` | TEXT DEFAULT '' | killCause 値または pre-claude stage 名 |
| `attempt` | INTEGER DEFAULT 1 | 1 起点の試行番号 |
| `is_retry` | INTEGER DEFAULT 0 | `attempt > 1` なら 1 |
| `rate_limit_reset_at` | INTEGER DEFAULT 0 | rate_limit_exceeded 時の ResetsAt (Unix 秒) |

既存 DB への migration は起動時に冪等に実行されます（`ALTER TABLE … ADD COLUMN … DEFAULT …`）。
