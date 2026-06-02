# Runbook: worktree orphan の削除時刻特定

> **用途**: `<repo>/main/.git/worktrees/<NAME>/` メタデータが削除された正確な時刻を
> ±1 秒精度で突き止め、orphan の根本契機を確定する。
> Issue #552 A 調査の残課題「項目 2」に対応する。

---

## 前提: 3 系統の情報源

| 系統 | 情報源 | 解像度 | auditd 不要? |
|---|---|---|---|
| A | git branch reflog | 秒 | ✓ |
| B | OS ファイル mtime / ctime | 秒 (nanosec) | ✓ |
| C | `worktree.remove` / `worktree.prune` sys_events (#559) | 秒 | ✓ |

3 系統を突き合わせて ±1 秒の削除時刻を確定する。

---

## 手順 1 — git reflog から worktree 操作の痕跡を抽出する

### 1-a. HEAD reflog (main worktree)

```bash
REPO=~/.symphony/symphony/main
git -C "$REPO" log -g --format="%gd %ci %gs" HEAD | head -40
```

> **注意**: `git worktree add / remove / prune` は main worktree の `HEAD` reflog を
> 変更しない。ここで見つかるのは "checkout: moving from A to B" や
> "reset: moving to …" などのブランチ操作のみ。削除時刻の特定には 1-b / 1-c を使う。

### 1-b. 対象ブランチの reflog

worktree add 時にブランチが作成された時刻が残る。

```bash
REPO=~/.symphony/symphony/main
BRANCH=feat/issue-NNN-<hash>   # 対象ブランチ名に置き換え

git -C "$REPO" log -g --format="%gd %ci %gs" "refs/heads/$BRANCH"
```

出力例:
```
refs/heads/feat/issue-42-abc 2026-05-01 12:34:56 +0900  branch: Created from HEAD
```

→ `worktree add` の実行時刻として使える。

### 1-c. worktrees/<NAME>/ ディレクトリが残っている場合

```bash
NAME=<worktree-name>   # 例: symphony--feat-issue-42-abc0def1
REPO=~/.symphony/symphony/main

stat "$REPO/.git/worktrees/$NAME"
```

ディレクトリが存在すれば mtime / ctime を直接取得できる（手順 2 参照）。

---

## 手順 2 — OS 側ファイルタイムスタンプで削除時刻を絞り込む

### 2-a. worktrees/<NAME>/ ディレクトリが残っている場合

```bash
NAME=<worktree-name>
REPO=~/.symphony/symphony/main

# Access / Modify / Change 時刻を表示
stat -c "atime=%x  mtime=%y  ctime=%z" "$REPO/.git/worktrees/$NAME"
```

- **mtime** — 中身の最終変更時刻 (worktree add 時に更新)
- **ctime** — メタデータ最終変更時刻 (inode の変更 = 削除直前に更新されることがある)
- 削除後はこのディレクトリ自体が消えているため、**親ディレクトリ** の mtime を使う。

### 2-b. worktrees/<NAME>/ が既に削除されている場合 — 親 mtime を使う

```bash
REPO=~/.symphony/symphony/main

# worktrees/ ディレクトリの mtime が最後に変わった時刻 = 最後に子が削除/追加された時刻
stat -c "mtime=%y  ctime=%z" "$REPO/.git/worktrees"
```

> ただしこの値は「最後の操作」の時刻であり、複数回削除があった場合は最終のみ反映される。
> 削除順序まで特定したい場合は auditd ログが必要（2-c 参照）。

### 2-c. auditd が有効な場合（最高精度）

```bash
NAME=<worktree-name>
REPO=~/.symphony/symphony/main

sudo ausearch -f "$REPO/.git/worktrees/$NAME" --format text 2>/dev/null | grep -E "rmdir|unlink|DELETE"
```

auditd が無効な場合のフォールバック: `find -newer` で削除前後の時刻を挟み込む。

```bash
# 削除が「2026-05-15 10:00:00」以降かつ「10:05:00」以前かを確認する例
find "$REPO/.git" -maxdepth 2 -newer /tmp/ref-before.touch -name "worktrees"
```

---

## 手順 3 — #559 の sys_events と突き合わせる

```bash
# sys_events から worktree.remove / worktree.prune / worktree.archive を取得
sqlite3 ~/.config/symphony/metrics.db \
  "SELECT created_at, op, phase, body
   FROM sys_events
   WHERE op IN ('worktree.Remove','worktree.prune','worktree.archive')
   ORDER BY created_at DESC
   LIMIT 20;"
```

#559 で追加された `worktree.prune` / `worktree.remove` / `worktree.archive` イベントが
あれば、`created_at` が削除の上限時刻となる。

---

## 時刻突き合わせ手順（まとめ）

```
T_branch  = 1-b で取得したブランチ作成時刻 (worktree add の上限)
T_wmtime  = 2-a / 2-b で取得した worktrees/<NAME>/ または worktrees/ の mtime
T_sysevent= 3 で取得した sys_events の created_at (worktree.remove 等)

削除時刻の推定区間: T_wmtime ≦ 実削除時刻 ≦ T_sysevent
```

- `T_wmtime` と `T_sysevent` が 1 秒以内に収まれば **±1 秒で確定**
- 差が大きい場合は auditd ログ (2-c) が必要
- #571 で追加された `worktree.gitdir_link_broken` bot_events があれば、
  **リンクが壊れた瞬間** が更に絞り込める

---

## コマンド一式（コピペ用）

```bash
# 変数を設定
REPO=~/.symphony/symphony/main
NAME=<worktree-name>   # 例: symphony--feat-issue-42-abc0def1
BRANCH=feat/issue-<N>-<hash>

# A: branch reflog で add 時刻確認
git -C "$REPO" log -g --format="%ci %gs" "refs/heads/$BRANCH" | head -5

# B: worktrees dir mtime (ディレクトリが残っている場合)
stat -c "mtime=%y  ctime=%z" "$REPO/.git/worktrees/$NAME" 2>/dev/null \
  || stat -c "mtime=%y  ctime=%z" "$REPO/.git/worktrees"

# C: sys_events (prune/remove)
sqlite3 ~/.config/symphony/metrics.db \
  "SELECT created_at, op, phase FROM sys_events
   WHERE op LIKE 'worktree.%' ORDER BY created_at DESC LIMIT 10;"

# D: gitdir_link_broken bot_events (#571)
sqlite3 ~/.config/symphony/state.db \
  "SELECT created_at, event_type, body FROM bot_events
   WHERE event_type = 'worktree.gitdir_link_broken'
   ORDER BY created_at DESC LIMIT 10;"
```

---

## 関連

- **#552** — 親 issue (orphan 根本対策)
- **#559** — worktree prune / remove / archive イベント記録
- **#571** — 本 runbook の実装 issue (gitdir 整合チェック追加)
