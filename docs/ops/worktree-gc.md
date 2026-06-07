# Worktree GC 運用ガイド

> **関連 issue**: [#615](https://github.com/rengotaku/symphony/issues/615) (親) / [#641](https://github.com/rengotaku/symphony/issues/641) (GC スキャナ実装)

Symphony の worktree GC は、Issue が close 済み（かつ紐づく PR があれば merged 済み）の worktree を自動検出・削除するバックグラウンドタスクです。

---

## 概要 — GC が何をするか / しないか

| する | しない |
|---|---|
| `created_by=daemon` かつ Issue close 済み (+ PR merged 済み) の worktree を検出する | `created_by=manual` の worktree を削除する |
| `dry_run` モードでは候補をログ出力・`worktree.gc_skipped` イベント記録のみ行う | 未コミット変更・stash・detached HEAD などの git 内部状態を判定材料にする |
| `delete` モードでは `git worktree remove` + `git branch -d`（ローカルブランチのみ）を実行する | リモート追跡ブランチ（`origin/feat/...`）を削除する |
| 削除後に `worktree.gc_removed` イベントを `sys_events` に記録する | DB テーブルのスキーマを変更する |
| PR merged 状態を GitHub API で都度照会する（Decision Log #6）| PR 状態をローカルにキャッシュする |

> **Decision Log #9**: 初期デプロイは `dry_run` モードで観察→問題なければ `delete` モードへ切替という段階導入が確定済み。

---

## デフォルト挙動

daemon 起動時のデフォルト設定:

| config キー | デフォルト値 | 環境変数 |
|---|---|---|
| `worktree_gc.enabled` | `true` | `SYMPHONY_WORKTREE_GC_ENABLED` |
| `worktree_gc.mode` | `dry_run` | `SYMPHONY_WORKTREE_GC_MODE` |
| `worktree_gc.interval` | `6h` | `SYMPHONY_WORKTREE_GC_INTERVAL` |

**デフォルトでは GC は有効だが `dry_run` モードで起動する**。ファイルシステムへの変更は行われず、候補が `worktree.gc_skipped`（理由: `dry_run`）として記録されるのみ。

---

## dry-run モードの確認手順

### 1. WorktreesPage の GC 候補列を確認する

Web UI の **WorktreesPage** を開き、GC 列のバッジを確認する。

| バッジ | 意味 |
|---|---|
| `GC候補` | dry-run で削除対象として検出された (skip reason: `dry_run`) |
| `stale` | Issue は close されているが PR が未マージ |
| `保護` | `created_by=manual` または未知の `created_by` |
| `safe` | GC 対象外（Issue open、またはまだスキャンなし） |

### 2. 履歴セクションで `gc_skipped` を確認する

WorktreesPage の下部「GC 履歴」セクション、または API で確認する:

```bash
curl -s http://localhost:PORT/api/worktrees/gc/history | \
  python3 -c "import sys,json; d=json.load(sys.stdin); [print(r['ts'], r['op'], r['target_repo'], r.get('attrs','')) for r in d['data']]"
```

`dry_run` スキップが正常に記録されている例:

```
2026-06-10T06:00:01Z  worktree.gc_skipped  owner/repo  {"reason":"dry_run"}
```

### 3. `Dry-run スキャン` ボタンで即時確認する

WorktreesPage の「Dry-run スキャン」ボタン（Decision Log #13）を押すと、daemon の `RunWorktreeGCOnce` を一度だけ dry-run で実行する。結果は履歴セクションに反映される。

---

## 自動削除モードへの切替手順

### ステップ 1 — dry-run 観察期間（推奨 1〜2 週間）

`mode=dry_run` のままで GC スキャンを 1〜2 週間走らせ、候補を観察する。

### ステップ 2 — `worktree.gc_skipped` (理由: `dry_run`) の集計と誤検出確認

以下の SQL で dry-run スキップイベントを集計し、削除すべきでないものが候補に出ていないかを確認する:

```bash
sqlite3 ~/.config/symphony/metrics.db \
  "SELECT created_at, target_repo, target_number, attrs
   FROM sys_events
   WHERE op = 'worktree.gc_skipped'
     AND attrs LIKE '%\"reason\":\"dry_run\"%'
   ORDER BY created_at DESC
   LIMIT 50;"
```

API で確認する場合:

```bash
curl -s "http://localhost:PORT/api/worktrees/gc/history?limit=200" | \
  python3 -c "
import sys, json
d = json.load(sys.stdin)
dry_runs = [r for r in d['data'] if r.get('op') == 'worktree.gc_skipped' and '\"dry_run\"' in r.get('attrs','')]
print(f'dry_run スキップ数: {len(dry_runs)}')
for r in dry_runs[:10]:
    print(r['ts'], r['target_repo'], r.get('target_number'), r['attrs'])
"
```

確認ポイント:
- 列挙された `target_repo#target_number` の Issue が実際に close 済みか
- 削除すると困る worktree（手動作業中など）が混入していないか
- `created_by=manual` の worktree が `保護` バッジになっているか（GC 対象外）

### ステップ 3 — config を `mode=delete` に変更して daemon を再起動

`~/.config/symphony/config.toml` の `[worktree_gc]` セクションを追加または更新する:

```toml
[worktree_gc]
enabled  = true
mode     = "delete"
interval = "6h"
```

daemon を再起動する:

```bash
# systemd ユーザーモードの場合
systemctl --user restart symphony.service

# 直接起動の場合
symphony daemon &
```

> **注意**: config の変更は daemon 再起動後に有効になる。

次回スキャン時（または Web UI の「Dry-run スキャン」ボタン押下後）から実際に `git worktree remove` が実行される。削除された worktree は `worktree.gc_removed` イベントとして `sys_events` に記録される。

---

## 切戻し手順

`mode=dry_run` に戻すだけで実削除を停止できる:

```toml
[worktree_gc]
mode = "dry_run"
```

daemon を再起動:

```bash
systemctl --user restart symphony.service
```

> ⚠️ **既に削除された worktree は復元できない**。`git worktree remove` でディレクトリが削除され、`git branch -d` でローカルブランチも削除済みのため、元に戻す手段はない。切戻しは「これ以上削除しない」を意味するのみ。

---

## 監査手順

### sys_events から `worktree.gc_removed` を時系列で確認する

**SQL:**

```bash
sqlite3 ~/.config/symphony/metrics.db \
  "SELECT created_at, target_repo, target_number, phase, attrs
   FROM sys_events
   WHERE op = 'worktree.gc_removed'
   ORDER BY created_at DESC
   LIMIT 20;"
```

**curl (API):**

```bash
curl -s "http://localhost:PORT/api/worktrees/gc/history?limit=50&offset=0" | \
  python3 -c "
import sys, json
d = json.load(sys.stdin)
removed = [r for r in d['data'] if r.get('op') == 'worktree.gc_removed']
print(f'削除済み worktree 数: {len(removed)}')
for r in removed:
    attrs = json.loads(r.get('attrs', '{}'))
    print(r['ts'], r['target_repo'], r.get('target_number'),
          attrs.get('path',''), attrs.get('branch',''))
"
```

`attrs` の JSON には以下が含まれる:

| フィールド | 説明 |
|---|---|
| `path` | 削除された worktree のディレクトリパス |
| `branch` | 削除されたローカルブランチ名 |

ページネーション: `?limit=N&offset=M`（最大 limit=200）。

### `worktree.gc_skipped` のスキップ理由別集計

```bash
sqlite3 ~/.config/symphony/metrics.db \
  "SELECT json_extract(attrs, '$.reason') AS reason, COUNT(*) AS cnt
   FROM sys_events
   WHERE op = 'worktree.gc_skipped'
   GROUP BY reason
   ORDER BY cnt DESC;"
```

---

## 既知の制限

- **PR merged 状態は API 都度照会**（Decision Log #6）: GitHub API 障害またはレート制限が発生した場合、PR 状態を取得できない worktree は `worktree.gc_skipped`（理由: `error: ...`）として記録され、削除されない。次回スキャン時に再試行される。
- **`git branch -d` 失敗時はブランチが残る**: `git worktree remove` 後に `git branch -d` が失敗した場合（例: マージ未検出）、ブランチは残るが worktree ディレクトリは既に削除済み。`gc_removed` イベントは記録される。
- **interval の変更は再起動が必要**: `worktree_gc.interval` を変更しても、現在走行中の周期タスクには反映されない。daemon 再起動が必要。

---

## FAQ

### `created_by=manual` の worktree は対象になるか

**ならない**。`.symphony-meta.json` の `created_by` フィールドが `"manual"` の worktree は判定段階でスキップされ、`worktree.gc_skipped`（理由: `manual`）として記録される（Decision Log #11）。

### 未コミット変更がある worktree は守られるか

**守られない**（Decision Log #1）。GC の判定条件は Issue の状態のみであり、worktree 内の git 状態（未コミット変更・stash・detached HEAD 等）は考慮しない。`delete` モードへ切替前に `dry_run` 期間中に手動で確認すること。

### branch ref（ローカルブランチ）は残るか

**残らない**。`git worktree remove` に加えて `git branch -d <branch>` を実行し、ローカルブランチも削除する（Decision Log #10）。ただしリモート追跡ブランチ（`origin/feat/...`）は削除しない。

### GC を完全に無効化したい場合は

```toml
[worktree_gc]
enabled = false
```

daemon を再起動する。`enabled=false` の場合、周期タスク自体が起動されない。

### 手動でスキャンを即時実行したい場合は

Web UI の **WorktreesPage → Dry-run スキャン** ボタンを押す。`mode=delete` の場合でも、ボタンからは常に dry-run で実行される（実削除は行われない）。
