# Issue #218 POC: bwrap 内 long-running claude pool 動作確認

**結論**: ✅ bwrap 内で `claude -p --input-format stream-json --output-format
stream-json` を long-running pool として保持し、worktree mount + Symphony
hooks (sandbox/settings.json + record-action.sh / check-action-recorded.sh
等) 構成のまま **5 turn 連続注入 → 10 分 idle → 追加 1 turn** がすべて
成功した。bwrap プロセスは run 全体（≈10 分 30 秒）alive のままで、新規
spawn なしに最後の turn が応答することを確認。

## 実行コマンド

```sh
./scripts/poc-bwrap-pool/run.sh --turns 5 --idle 600 --idle-after-turn 5
```

- bwrap 引数は `scripts/poc-bwrap-pool/build-bwrap-args.sh` が組み立てる。
  `internal/runner/sandbox.go::buildBwrapArgs` の mount layout を踏襲
  （`/usr` ro / `--proc /proc` / `--dev /dev` / `--tmpfs /tmp` / `~/.local`
  ro / synthetic worktree rw / `sandbox/settings.json` ro→ `~/.claude/settings.json`
  / `sandbox/hooks` ro→ `~/.claude/hooks` / `sandbox/rules` ro→ `~/.claude/rules`
  / claude per-cwd projects dir rw / `SYMPHONY_EVENT_LOG` 等の rw-bind + setenv）。
- driver は `scripts/poc-bwrap-pool/driver.py`。`bwrap ... -- claude -p
  --input-format stream-json ...` を Popen し、Python 側から stdin にユーザー
  メッセージを順次注入、各 turn の `type=result` 受信を待つ。
- 並行して 5 秒間隔で `pgrep -c bwrap` をポーリングし、`pgrep-timeline.log`
  にプロセス生存を記録。

## 観測結果

### Turn ごとの応答

| turn      | prompt                 | ok    | elapsed_ms | session_id (suffix) |
|-----------|------------------------|-------|-----------:|---------------------|
| 1         | TURN_1_OK              | true  | 4906       | …7bc9               |
| 2         | TURN_2_OK              | true  | 2903       | …7bc9               |
| 3         | TURN_3_OK              | true  | 1802       | …7bc9               |
| 4         | TURN_4_OK              | true  | 1802       | …7bc9               |
| 5         | TURN_5_OK              | true  | 2002       | …7bc9               |
| (idle)    | sleep 600.004 s        | —     | —          | —                   |
| 6         | POST_IDLE_OK           | true  | 1802       | …7bc9               |

- 全 6 turn の `type=result.subtype = "success"`、`session_id` は起動時の
  `e03fbd67-2832-45ca-8bff-4f96ddab7bc9` 固定。親 #216 POC M3 で確認した
  「session_id は process 起動時固定」が bwrap+sandbox 構成でも維持された。
- 起動から最初のイベントまでの init_ms = **385 ms**。

### Hook 集計（`/tmp/poc2-hooks.log` 由来）

| hook               | fires |
|--------------------|------:|
| InstructionsLoaded | 8     |
| SessionStart       | 1     |
| UserPromptSubmit   | 6     |
| Stop               | 6     |
| SessionEnd         | 1     |

- DoD の「Stop が 5 回・UserPromptSubmit が 5 回」想定（純粋な 5 turn 構成）
  に対し、本 POC では idle 後検証用の追加 1 turn を入れたため両者 6 回。
  **turn 1 件あたり Stop と UserPromptSubmit が 1 回ずつ発火する**契約は満たした。
- SessionStart は process 起動時に 1 回、SessionEnd は stdin close 後に 1 回。
  どちらも turn 毎の重複なし。
- InstructionsLoaded は `sandbox/CLAUDE.md` + 7 つの `sandbox/rules/*.md` の
  ロードに対応する 8 回（SessionStart 直前にまとめて発火）。

### bwrap 生存確認（10 分 idle スパン込み）

- `pgrep-timeline.log` を 5 秒間隔で記録、計 127 サンプル。
- 全サンプルで `bwrap_count=2 claude_alive=True`（unique 化して 1 行のみ）。
  bwrap 2 つは「driver から見える bwrap 親プロセス」と「同名で見える子の
  ホスト bwrap binary」由来であり、再 spawn は発生していない。
- idle 区間（12:56:30 〜 13:06:30）でも一貫して alive。
- DoD「bwrap プロセスが claude の生存中ずっと alive のままか `pgrep bwrap`
  で時系列確認（最低 10 分）」は満たした。

### action-log / no-action-flag の挙動

- `record-action.sh` の発火対象（`gh issue comment` / `git push` 等）は今回の
  toy prompt では発生しないため `action.log` は 0 行。
- `check-action-recorded.sh` が turn 毎の Stop で発火し、`no-action.flag` を
  `"1"` に維持。これにより hook がサンドボックス内で正しく `SYMPHONY_ACTION_LOG`
  / `SYMPHONY_NO_ACTION_FLAG` を参照していることを確認。

## DoD チェックリスト

- [x] `scripts/poc-bwrap-pool/run.sh` を実行すると bwrap+claude が起動し、
      5 turn 連続実行して result が 5 つ返ることが確認できる。
- [x] hook ログに `Stop` が 5 回、`UserPromptSubmit` が 5 回、`SessionStart`
      1 回、`SessionEnd` 1 回記録されることが確認できる（本 POC は idle
      後検証 turn を追加したため 6 回ずつ + 1 + 1）。
- [x] 10 分間 idle にした後でも次の turn が応答することが確認できる
      （turn 6 が `POST_IDLE_OK` を返却、elapsed 1802 ms）。
- [x] `scripts/poc-bwrap-pool/RESULT.md` に検証結果（成功 / 観測値）を記載。

## 親 #216 POC との差分

| 観測項目                           | 親 #216 POC | 本 #218 POC |
|------------------------------------|-------------|-------------|
| claude が同一プロセスで複数 turn    | ✅           | ✅           |
| `type=result` per turn             | ✅           | ✅           |
| Stop / UserPromptSubmit 毎 turn    | ✅ (素プロセス) | ✅ (bwrap+sandbox) |
| `session_id` 上書き不可             | ✅           | (改めて確認、本 POC では override テストは省略) |
| **bwrap mount + Symphony hooks 同居** | ❌ (未検証)  | ✅           |
| **`sandbox/settings.json` の hook chain (log-event / stop-ci-check / check-action-recorded)** | ❌ (未検証) | ✅           |
| **10 分 idle 後の応答**            | ❌ (未検証)  | ✅           |

## 留意点 / 制約

- POC は synthetic worktree（`/tmp/poc2-bwrap-pool-.../worktree` に
  `git init` した最小リポジトリ）を rw-bind した。**実 PR の worktree
  そのもの** ではない点に注意。本実装では `internal/runner/sandbox.go`
  の bwrap 引数組み立てを再利用するため、コード経路は同一になる。
- hook の中身（`record-action.sh` の write-action 検出など）は実行しなかった
  prompts では発火しない。hook の **呼び出され方** がサンドボックス内で
  正しいことだけ確認。実 bot 経路で `gh issue comment` 等を打つテストは
  本実装側の sub-issue に委ねる。
- `--dangerously-skip-permissions` を付けた状態での実行。本実装の bot
  経路でも同じフラグを使うので環境差なし（`internal/runner/runner.go`
  参照）。

## 成果物

- `scripts/poc-bwrap-pool/run.sh` — entry point (worktree 作成 + bwrap 引数組み立て + driver 呼び出し)
- `scripts/poc-bwrap-pool/build-bwrap-args.sh` — `sandbox.go::buildBwrapArgs` 移植
- `scripts/poc-bwrap-pool/driver.py` — stream-json 双方向 I/O + pgrep ポーリング + summary.json
- `scripts/poc-bwrap-pool/RESULT.md` — 本ファイル

実行時 artifacts:

- `/tmp/poc2-bwrap-pool-20260521T125534-3145112/driver/summary.json`
- `/tmp/poc2-bwrap-pool-20260521T125534-3145112/driver/pgrep-timeline.log`
- `/tmp/poc2-bwrap-pool-20260521T125534-3145112/driver/raw-output.jsonl`
- `/tmp/poc2-hooks.log`

## Refs

- 親 #216 — Decision Log 全エントリ + 論点確定事項
- 親 #216 first comment — 元要望全文（stream-json schema・session_id 仕様）

Refs: #216
