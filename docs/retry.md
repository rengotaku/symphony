# Runner Auto Retry

> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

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

## 失敗コメント文面（cause 別ガイダンス）

run が失敗すると Issue にコメントが投稿されます。`attempt >= 2` の場合は本文に `Attempt: N/M` 行が追加されます。

### Mention retry 文法

| コマンド | 対象 |
|---|---|
| `@symphony:opus retry` | auto / mention-required class の再走 |

`:<model>` は必須（`@symphony retry` は reject されます）。infra-failure class は `retry` では受理されません。status を Ready に手動変更してください。

### Cause × 失敗コメント文面

| cause | class | 文面の要点 |
|---|---|---|
| `heartbeat_killed` | auto | ストリーム停滞で停止。自動再走される。 |
| `rate_limit_exceeded` | auto | rate limit 到達。reset (UTC): `<time>` 以降に自動再走。 |
| `context_fetch` | auto | Issue コンテキスト取得失敗。自動再走。 |
| `timeout` | mention | タイムアウト。`@symphony:opus retry` で再走可。タスクが大きい場合は分割推奨。 |
| `no_pr_created` | mention | Claude が PR 未作成で完了。`@symphony:opus retry` で再走。 |
| `worktree` | mention | worktree セットアップ失敗。`@symphony:opus retry` で再走。git-crypt 等を確認。 |
| `worktree_ensure_clone` | mention | main worktree clone 失敗。`@symphony:opus retry` で再走。git-crypt 等を確認。 |
| `runtime_error` | infra | 実行環境エラー (人手介入推奨)。log 確認後、status を Ready に手動変更して再走。 |
| `prompt_render` | infra | prompt 構築エラー (実装バグの可能性)。報告推奨。解決後、status を Ready に手動変更。 |
| `oauth_refresh` | infra | OAuth token refresh 失敗。daemon log 確認後、status を Ready に手動変更して再走。 |
| `install_token` | infra | GitHub App install token 取得失敗。daemon log 確認後、status を Ready に手動変更して再走。 |
| `proxy` | infra | proxy 起動失敗。daemon log 確認後、status を Ready に手動変更して再走。 |
| `setup_log_dir` | infra | ログディレクトリ作成失敗。daemon log 確認後、status を Ready に手動変更して再走。 |
| (unknown) | infra | 実行環境エラー (人手介入推奨)。原因確認後、status を Ready に手動変更して再走。 |

auto class で `attempt >= maxAttempts` に到達した場合、ガイダンス末尾に「試行上限に到達済み。`@symphony:opus retry` で手動再走してください。」が追加されます。

infra-failure class は `@symphony:opus retry` では受理されません（😕 reaction）。原因を確認・修正後、status を Ready に手動変更して再走してください。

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
