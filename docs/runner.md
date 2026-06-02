> **俯瞰**: daemon 全体のサブプロセス構成は [`docs/2.1-subprocesses-overview.md`](2.1-subprocesses-overview.md) を参照してください。

# Runner

> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

Symphony の runner は `claude -p --output-format stream-json` を bubblewrap サンドボックス内で実行し、stream-json イベントを読みながら idle タイムアウト watchdog を動作させます。

## Heartbeat Watchdog

`runClaudeStreamingLoop` は `HeartbeatCheckInterval`（デフォルト 30s）ごとにティックし、以下を評価します。

```
deadline = max(
    lastActivity + idleThreshold,
    pushGraceUntil,
    compactGraceUntil,
)

if now > deadline:
    heartbeat_killed = true
    SIGTERM → SIGKILL process group
```

`idleThreshold` は `inFlightTools` の有無で切り替わります:
- tool_use が 1 件以上 in-flight → `ToolIdleTimeout`（デフォルト 15m）
- 0 件 → `IdleTimeout`（デフォルト 5m）

### pushGraceUntil

`git push` / `gh pr create` の tool_result 成功時に `now + CIPushGrace`（デフォルト 10m）にセットされます。CI が走り始めた直後の idle kill を防ぎます。

hard cap: `runStart + ClaudeTimeout` で頭打ち。

### compactGraceUntil (#127)

main run 中に Claude が `/compact` を実行すると stdout の stream-json が数十秒〜数分間停止します。この間に watchdog が idle kill しないよう、Claude Code の hook events (`<runID>-events.jsonl`) を tail して検出します。

- `PreCompact` 検出 → `compactGraceUntil = max(compactGraceUntil, now + CompactGrace)`
- `PostCompact` / `Stop` 検出 → `compactGraceUntil = now`（即 expire）

hard cap: `runStart + ClaudeTimeout` で頭打ち。

**両方の grace が active な場合は `max` を取るため、push + compact が重なっても正しく動作します。**

## 設定項目

`[runner]` セクション（`~/.config/symphony/config.toml` または env var）:

| キー | env | デフォルト | 説明 |
|------|-----|-----------|------|
| `claude_timeout` | `SYMPHONY_RUNNER_CLAUDE_TIMEOUT` | `30m` | 外側の `timeout(1)` ハードデッドライン |
| `idle_timeout` | `SYMPHONY_RUNNER_IDLE_TIMEOUT` | `5m` | tool 無し時の idle threshold |
| `tool_idle_timeout` | `SYMPHONY_RUNNER_TOOL_IDLE_TIMEOUT` | `15m` | tool in-flight 時の idle threshold |
| `heartbeat_check_interval` | `SYMPHONY_RUNNER_HEARTBEAT_CHECK_INTERVAL` | `30s` | watchdog tick 間隔 |
| `ci_push_grace` | `SYMPHONY_RUNNER_CI_PUSH_GRACE` | `10m` | git push 後の grace 期間 |
| `compact_grace` | `SYMPHONY_RUNNER_COMPACT_GRACE` | `5m` | /compact 中の grace 期間 (#127) |

## Heartbeat イベント

watchdog は各 tick で `.log` に JSON Lines を書きます:

```json
{
  "ts": "2026-05-16T12:00:00Z",
  "kind": "heartbeat",
  "elapsed_min": 5,
  "modified": 3,
  "tools": 12,
  "last_tool": "Bash",
  "api": 4,
  "phase": "writing",
  "ci_grace": "2026-05-16T12:10:00Z",
  "compact_grace": "2026-05-16T12:05:00Z"
}
```

- `ci_grace`: push grace が active な間 RFC3339 timestamp、非アクティブ時は省略
- `compact_grace`: compact grace が active な間 RFC3339 timestamp、非アクティブ時は省略

## events.jsonl tail

`<runID>-events.jsonl` は runner がブランク作成し、Claude Code の hook script が JSON Lines を追記します。watchdog goroutine とは別の tail goroutine が 100ms 間隔で poll します。

- ファイルが存在しない場合: 30s リトライ → warn ログ 1 行 → compact 検出なしで継続（フォールバック）
- partial line（改行未着）: 次の poll まで内部バッファに保留
- goroutine 終了: `stopTail` channel close で安全に終了
- **data フィールドの内容はログに出力しない**（秘密漏洩防止）
