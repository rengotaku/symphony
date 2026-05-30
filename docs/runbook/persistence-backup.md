# Runbook: 永続化レイヤの backup / restore / upgrade

構成の全体像は [`docs/persistence.md`](../persistence.md) を先に読むこと。

## 1. 定常 backup

### 何を backup するか

| 対象 | パス | 種別 |
|---|---|---|
| bot 状態 | `~/.config/symphony/state.db` | SQLite WAL モード |
| メトリクス | `~/.config/symphony/metrics.db` | SQLite WAL モード |
| システムイベントログ | `~/.config/symphony/logs/sys-events/` | jsonl ディレクトリ |
| bot イベントログ | `~/.config/symphony/logs/bot-events/` | jsonl ディレクトリ |
| worktree スナップショット | `~/.config/symphony/logs/worktree-snapshots/` | jsonl ディレクトリ |

### SQLite の backup 手順

**daemon が起動中でも安全に取得できる**。SQLite の `.backup` コマンドはホットバックアップを行う（WAL のコピーを含むため整合性が保証される）。

```bash
# 1. daemon が WAL チェックポイントされた状態を取得
sqlite3 ~/.config/symphony/state.db ".backup /path/to/backup/state-$(date +%Y%m%d).db"
sqlite3 ~/.config/symphony/metrics.db ".backup /path/to/backup/metrics-$(date +%Y%m%d).db"

# 2. backup が壊れていないか確認（integrity_check は OK のみ返せば正常）
sqlite3 /path/to/backup/state-$(date +%Y%m%d).db "PRAGMA integrity_check;"
sqlite3 /path/to/backup/metrics-$(date +%Y%m%d).db "PRAGMA integrity_check;"
```

**確認ポイント:**
- `integrity_check` が `ok` 以外を返したら backup を破棄して再取得する
- `-wal` / `-shm` ファイルを直接コピーしないこと（整合性が壊れる）。必ず `.backup` コマンドか `cp` + `VACUUM INTO` を使う

代替（`VACUUM INTO`、コピー先は新規ファイルのみ）:
```bash
sqlite3 ~/.config/symphony/state.db "VACUUM INTO '/path/to/backup/state-$(date +%Y%m%d).db';"
```

### jsonl の backup 手順

jsonl は append-only で、書き込み中のファイルも途中までコピーすれば過去分は完全に取得できる。

```bash
# rsync で差分コピー（--ignore-existing で当日書き込み中ファイルも送る）
rsync -av ~/.config/symphony/logs/ /path/to/backup/logs/

# または tar で圧縮アーカイブ
tar -czf /path/to/backup/logs-$(date +%Y%m%d).tar.gz -C ~/.config/symphony logs/
```

**確認ポイント:**
- gzip ファイルの整合性チェック: `find /path/to/backup/logs -name '*.jsonl.gz' -exec gzip -t {} \;`
- コピー中に housekeeping が古いファイルを削除する可能性があるが、backup 先にはすでにコピーされているため問題ない

---

## 2. restore 手順

### 2-a. state.db の破損時（起動エラー "database disk image is malformed" 等）

**症状:** daemon が起動時に `open state db: ... malformed` または `SQLITE_CORRUPT` を出力して終了する。

```bash
# 1. daemon を停止
pkill symphony  # または systemctl stop symphony-daemon symphony-web

# 2. 破損 DB を待避（削除せず保持）
mv ~/.config/symphony/state.db ~/.config/symphony/state.db.broken
mv ~/.config/symphony/state.db-wal ~/.config/symphony/state.db-wal.broken 2>/dev/null || true
mv ~/.config/symphony/state.db-shm ~/.config/symphony/state.db-shm.broken 2>/dev/null || true

# 3. backup から restore
cp /path/to/backup/state-YYYYMMDD.db ~/.config/symphony/state.db

# 4. 整合性確認
sqlite3 ~/.config/symphony/state.db "PRAGMA integrity_check;"

# 5. daemon 再起動
# daemon は起動時に botThreadsAlters を適用するため、
# backup が若干古くても schema migration は自動で追いつく
symphony daemon
```

**restore 後に起きうること:**
- backup 取得後の bot state 更新（poll 結果・token カウント等）は失われる
- 次回 poll で GitHub から最新状態を再取得するため、bot 動作は自動で回復する
- `last_event_at` が空の行があっても daemon の backfill が起動時に補完する

### 2-b. metrics.db の破損時

```bash
pkill symphony
mv ~/.config/symphony/metrics.db ~/.config/symphony/metrics.db.broken
cp /path/to/backup/metrics-YYYYMMDD.db ~/.config/symphony/metrics.db
sqlite3 ~/.config/symphony/metrics.db "PRAGMA integrity_check;"
symphony daemon
```

**restore 後に起きうること:**
- backup 取得後の impl run 結果は web ダッシュボードに表示されない
- impl 自体は再実行されないため、実際の実装作業のロスはない
- 欠損分は後から手動でログから補完することは可能（jsonl にすべての op が記録されている）

### 2-c. ロールバック（意図的な状態巻き戻し）

`state.db` を古い時点に戻すことで bot の処理状態をリセットできる。

```bash
# 例: 特定 Issue の処理状態だけをリセットしたい場合はロールバックより SQL が適切
sqlite3 ~/.config/symphony/state.db \
  "UPDATE bot_threads SET status = '', worktree_path = '' WHERE thread_key = 'owner/repo#123';"

# DB 全体をロールバックする場合（危険: すべての状態が巻き戻る）
pkill symphony
cp /path/to/backup/state-YYYYMMDD.db ~/.config/symphony/state.db
symphony daemon
```

**注意:** ロールバック後は `bot_threads.status` が現実の GitHub 状態と乖離する可能性がある。
daemon の次回 poll で GitHub の最新ステータスを取得して上書きされるが、乖離している間に
誤った dispatch が走らないよう、ロールバック直後に対象スレッドを監視すること。

---

## 3. 旧 `metrics.db`（混在版）からのアップグレード手順

#378 / #379 の対応で、`state.db` は `metrics.db` から分離されました。
アップグレード前の `metrics.db` には `bot_*` テーブルと `detection_events` が混在しています。

### 自動移行の仕組み

daemon 起動時に `internal/metrics/migrateMetricsToState` が自動で実行されます:

1. `state.db` が存在しない かつ `metrics.db` に `bot_threads` 等が存在する → 移行を実行
2. `state.db.tmp` を作成してスキーマを適用
3. `metrics.db` を read-only で ATTACH し、1000 行ずつバッチコピー
4. 各テーブルの行数を照合（不一致なら abort）
5. `state.db.tmp` → `state.db` にアトミックにリネーム
6. `metrics.db` 側の bot/state テーブルは **drop しない**（旧バイナリとの後方互換のため）

### アップグレード手順

```bash
# 1. 現状確認
sqlite3 ~/.config/symphony/metrics.db ".tables"
# bot_threads 等が表示されれば旧版 metrics.db

# 2. 事前 backup（移行失敗に備えて必ず取得する）
sqlite3 ~/.config/symphony/metrics.db ".backup /tmp/metrics-pre-upgrade.db"

# 3. 新バイナリで daemon を起動（移行は自動実行される）
symphony daemon
# ログに "metrics: migrated state tables from metrics.db to state.db" が出れば成功

# 4. 確認
sqlite3 ~/.config/symphony/state.db ".tables"
# bot_threads, bot_quota ... が表示されることを確認

sqlite3 ~/.config/symphony/state.db "SELECT COUNT(*) FROM bot_threads;"
# 移行前の行数と一致すること
```

### 移行失敗時の対処

```bash
# 状況確認（エラーログを確認する）
journalctl -u symphony-daemon --since "5 minutes ago" | grep -i "migrat\|state.db"

# state.db.tmp が残っていれば削除（次回起動で再試行される）
rm -f ~/.config/symphony/state.db.tmp
rm -f ~/.config/symphony/state.db.tmp-wal
rm -f ~/.config/symphony/state.db.tmp-shm

# metrics.db が壊れていないか確認
sqlite3 ~/.config/symphony/metrics.db "PRAGMA integrity_check;"

# 問題が解消したら再起動（移行が再試行される）
symphony daemon
```

**移行を手動で確認する場合:**

```bash
# metrics.db と state.db の行数を突き合わせる
for t in bot_threads bot_repos bot_quota bot_mentions bot_project_items \
         bot_issue_prs bot_issue_worktrees bot_sessions bot_sync_proposals \
         detection_events; do
  src=$(sqlite3 ~/.config/symphony/metrics.db "SELECT COUNT(*) FROM $t;" 2>/dev/null || echo "N/A")
  dst=$(sqlite3 ~/.config/symphony/state.db   "SELECT COUNT(*) FROM $t;" 2>/dev/null || echo "N/A")
  echo "$t: metrics.db=$src  state.db=$dst"
done
```

### アップグレード後の cleanup

移行完了後も `metrics.db` 内の bot/state テーブルは残ります。ディスクが逼迫した場合は、
**新バイナリへの移行が組織全体で完了したことを確認してから** 旧テーブルを手動で削除できます。

```bash
# ⚠️ 旧バイナリが参照しなくなったことを確認してから実行
for t in bot_threads bot_repos bot_quota bot_mentions bot_project_items \
         bot_issue_prs bot_issue_worktrees bot_sessions bot_sync_proposals \
         sys_events bot_events detection_events; do
  sqlite3 ~/.config/symphony/metrics.db "DROP TABLE IF EXISTS $t;"
done
sqlite3 ~/.config/symphony/metrics.db "VACUUM;"
```

---

## 4. 旧 `symphony.service` から新 unit 構成への移行

#465 の対応で `symphony-daemon.service` / `symphony-web.service` の 2 unit が導入されました。
既存の `symphony.service`（ユーザー手製）を使用している場合の移行手順を示します。

### 移行手順

```bash
# 1. 旧 unit を停止・無効化（削除はしない）
sudo systemctl stop symphony.service
sudo systemctl disable symphony.service

# 2. 新 unit ファイルを install/systemd/ からコピーしてプレースホルダーを書き換える
#    詳細は install/systemd/README.md を参照
SYMPHONY_USER=operator
SYMPHONY_WORKDIR=/home/operator/symphony
SYMPHONY_BINDIR=/usr/local/bin

for f in symphony-daemon.service symphony-web.service; do
  sed \
    -e "s|PLACEHOLDER_USER|${SYMPHONY_USER}|g" \
    -e "s|PLACEHOLDER_WORKDIR|${SYMPHONY_WORKDIR}|g" \
    -e "s|PLACEHOLDER_BINDIR|${SYMPHONY_BINDIR}|g" \
    "install/systemd/${f}" | sudo tee "/etc/systemd/system/${f}" > /dev/null
done

# 3. systemd にユニット変更を通知して新 unit を起動
sudo systemctl daemon-reload
sudo systemctl enable --now symphony-daemon.service
sudo systemctl enable --now symphony-web.service

# 4. 動作確認
systemctl status symphony-daemon.service
systemctl status symphony-web.service
```

### 旧 unit ファイルの削除（任意）

新 unit で安定稼働を確認した後、必要であれば旧 unit ファイルを削除できます。

```bash
# ⚠️ 新 unit が正常に動いていることを確認してから実行
sudo rm /etc/systemd/system/symphony.service
sudo systemctl daemon-reload
```
