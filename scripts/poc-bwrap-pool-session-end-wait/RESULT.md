# Issue #220 派生 PoC: pool destroy 時の SessionEnd hook 完了 wait 手段の検証

**結論**:

1. ✅ **`SessionEnd` hook は graceful shutdown で確実に発火する** — stdin EOF / SIGTERM どちらでも `reason: "other"` で発火する。
2. ✅ **`SessionEnd` は claude プロセス exit より前に発火し、claude は hook 完了を待ってから exit する** — `sessionend_to_proc_exit` が常に正の値 (11ms / 456ms)。つまり **`proc.wait()` を待つだけで「SessionEnd hook が走った」が保証できる**。
3. ❌ **`SIGKILL` では `SessionEnd` は発火しない** — 当然だが negative case として確認。
4. ✅ **採用すべき検知手段は「claude プロセスの exit 待ち」のみ** — 別途 hook log のファイル監視は不要。

これにより #220 の destroy 実装は以下のシンプル形でよい:

```
SIGTERM 送信 → proc.wait(timeout=Ns) → exit code を読む
  - exit_code != -SIGKILL ならば SessionEnd hook は走った
  - timeout 到達なら SIGKILL → wait → (SessionEnd は走らない、警告ログ)
```

## 実行コマンド

```sh
./scripts/poc-bwrap-pool-session-end-wait/run.sh --strategy all --baseline-turns 2 --sigterm-grace-s 10
```

サンドボックス層 (`build-bwrap-args.sh`) は #218 と同一の mount layout。

## 検証手順

各 strategy について:

1. bwrap 内で `claude -p --input-format stream-json --output-format stream-json --session-id <S>` を起動
2. baseline 2 turn を流して session が real に書き込まれている状態にする
3. 終了シグナル送信 (`t_term_sent`)
4. hooks.log を tail する watcher thread が `SessionEnd` 行の出現時刻 (`t_sessionend_in_log`) を記録
5. `proc.wait()` で claude プロセス exit を待ち、`t_proc_exit` と exit_code を記録
6. delta 算出 (`term → sessionend`, `term → proc_exit`, `sessionend → proc_exit`)

検証した strategy:

- **stdin_close**: `proc.stdin.close()` で EOF を送る (graceful)
- **sigterm_then_kill**: `SIGTERM` → 最大 10s 待機 → 残っていれば `SIGKILL`
- **sigkill**: いきなり `SIGKILL` (negative case)

## 観測結果

### timing 一覧 (1 回実行ぶん)

| strategy | term→sessionend | term→proc_exit | sessionend→proc_exit | exit_code | SessionEnd 発火 | forced_kill |
|---|---:|---:|---:|---:|:---:|:---:|
| `stdin_close` | 18 ms | 474 ms | 456 ms | 0 | ✅ | — |
| `sigterm_then_kill` | 39 ms | 50 ms | 11 ms | -15 (SIGTERM) | ✅ | ❌ (grace 内に exit) |
| `sigkill` | — | 10 ms | — | -9 (SIGKILL) | ❌ | — |

### 発火した hook 一覧 (termination 後の差分)

| strategy | new hook events |
|---|---|
| stdin_close | `["SessionEnd"]` |
| sigterm_then_kill | `["SessionEnd"]` |
| sigkill | `[]` |

確認できたこと:

- **graceful shutdown (stdin_close / sigterm) のいずれも `SessionEnd` が確実に発火**。`reason: "other"` で発火する。
- **`SessionEnd` は proc exit より前**: `sessionend_to_proc_exit` が **常に正** (stdin_close で +456ms、sigterm で +11ms)。これは claude が hook 実行を内部で `await` してから exit していることを意味する。
- **SIGTERM で 50ms 程度で完全 shutdown 完了**: 10s grace は過剰だった (実測 50ms)。issue #220 の「10s grace」は十分な安全マージンを含んでいる。
- **SIGKILL では `SessionEnd` が走らない**: exit_code が `-9` で、hooks.log にも `SessionEnd` 行が現れない。SIGKILL は最終手段としてのみ使うべき。

### stderr 観察

graceful shutdown / SIGTERM どちらも claude は stderr に shutdown 関連の出力をしない（`stderr_tail: ""`）。
→ **stderr 監視は SessionEnd 完了の検知に使えない**。

### hook log の `reason` フィールド

graceful / SIGTERM どちらも `reason: "other"`。`"clear"` / `"logout"` / `"prompt_input_exit"` ではない。
→ **reason から原因を区別する用途には使えない**。原因は呼び出し側 (PoolManager) で記録する必要がある。

## 本実装 (#220) への示唆

### 採用設計

```go
// PoolManager.destroyPool の擬似コード
func (p *Pool) destroy(reason string, graceSec time.Duration) error {
    // 1. queue close（新規 turn 拒否）— 別実装

    // 2. SIGTERM 送信
    p.proc.Signal(syscall.SIGTERM)
    log.Info("pool destroy: sent SIGTERM", "key", p.key, "reason", reason)

    // 3. proc exit を待つ（claude が SessionEnd hook 完了を内部で wait してから exit する）
    done := make(chan error, 1)
    go func() { done <- p.proc.Wait() }()

    select {
    case err := <-done:
        // exit_code が SIGKILL (-9) でなければ SessionEnd hook は走った
        // PoC では SIGTERM で exit_code=-15 となるが、SessionEnd は確実に発火していた
        log.Info("pool destroy: clean exit", "key", p.key, "exit_err", err)
        return nil
    case <-time.After(graceSec):
        // 4. grace timeout: SIGKILL fallback (SessionEnd は犠牲)
        p.proc.Kill()
        <-done
        log.Warn("pool destroy: SIGKILL fallback used, SessionEnd hook skipped",
            "key", p.key, "reason", reason)
        return nil
    }
}
```

### 留意点 / 本実装で気を付けること

- **「最大 5s wait」は十分**: PoC では SIGTERM → 完全 shutdown が 50ms 程度。5s なら 100 倍のマージン。issue #220 本文の「最大 5 秒」は安全。
- **検知手段は exit 待ちのみで十分**: 別 goroutine で hooks.log を tail したり、ファイルマーカーを polling する必要は **無い**。設計を 1 段シンプルにできる。
- **SIGKILL fallback 時の警告ログ**: SessionEnd が走らないと action 記録 (record-action.sh) が走らない可能性。SIGKILL を使った時は **必ず WARN ログ** を残し、メトリクスで `pool_destroy_sigkill_total` を計上する設計が望ましい。
- **bwrap 越しのシグナル**: 本 PoC では `os.killpg(pid, sig)` で process group 全体に送った。`subprocess.Popen(..., start_new_session=True)` で新 session group を切ることで bwrap + claude を 1 グループで殺せる。Go 実装でも同等の設定 (`SysProcAttr.Setpgid: true`) が要る。

### #220 で不要になるもの

- ❌ 別 thread / goroutine で hook log をファイル監視する処理 — 不要 (proc exit 待ちで十分)
- ❌ ファイルマーカー (sessionend.flag 等) を hook が出力する仕組み — 不要
- ❌ stderr に出る特定マーカー文字列を検出するロジック — 不要

### #220 の destroy 実装で残るタスク

- per-pool worker goroutine の queue close + drain timeout
- SIGTERM → wait(grace) → SIGKILL fallback の Go 実装
- exit_code が SIGKILL だった場合の警告ログ + メトリクス

## 親 #216 POC / #218 / #219 PoC との比較

| 観測項目 | #218 PoC | #219 PoC | **本 PoC** |
|---|---|---|---|
| 同一プロセス複数 turn | ✅ | ✅ | ✅ |
| bwrap + Symphony hooks 同居 | ✅ | ✅ | ✅ |
| `/compact` 注入の挙動 | ❌ | ✅ | ❌ (スコープ外) |
| `--resume` 後の usage 挙動 | ❌ | ✅ | ❌ (スコープ外) |
| **SIGTERM で SessionEnd が走るか** | ❌ | ❌ | **✅ 確認** |
| **SessionEnd → proc exit の順序** | ❌ | ❌ | **✅ 確認** |
| **SIGKILL で SessionEnd が走らないこと** | ❌ | ❌ | **✅ 確認** |

## 留意点 / 制約

- 本 PoC は synthetic worktree (`/tmp/poc220-sessionend-.../worktree` の最小 git repo) を rw-bind した (#218 / #219 と同じ制約)。
- baseline 2 turn のみで session 構築。長時間動作している pool (例: 1 時間以上 idle 状態の pool) で SIGTERM 後の shutdown 挙動が変わる可能性は別途検証が必要。
- claude version は実行時に system/init event から確認 (本 PoC では 2.1.145 系想定)。

## 成果物

- `scripts/poc-bwrap-pool-session-end-wait/run.sh` — entry point
- `scripts/poc-bwrap-pool-session-end-wait/build-bwrap-args.sh` — bwrap 引数 (#218 / #219 と同一)
- `scripts/poc-bwrap-pool-session-end-wait/driver.py` — 3 strategy の検証 + hook log watcher
- `scripts/poc-bwrap-pool-session-end-wait/RESULT.md` — 本ファイル

実行時 artifacts (1 回実行ぶん):

- `/tmp/poc220-sessionend-<STAMP>-<PID>/driver/summary.json`
- `/tmp/poc220-sessionend-<STAMP>-<PID>/hooks.log`
- `/tmp/poc220-sessionend-<STAMP>-<PID>/driver/*-raw-output.jsonl`
- `/tmp/poc220-sessionend-<STAMP>-<PID>/driver/*-raw-stderr.log`

## Refs

- 親 #216 — Decision Log
- #218 — bwrap 内 long-running claude pool POC (本 PoC のサンドボックス層を踏襲)
- #219 — `/compact` 注入 + `--resume` 再起動 PoC (本 PoC の driver 構造を踏襲)
- #220 — pool eviction 戦略 (本 PoC の検証結果を destroy 実装に組み込む)

Refs: #216, #220
