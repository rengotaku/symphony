# Issue #219 確認 PoC: `/compact` 注入 と `--resume` 再起動の動作検証

**結論**:

1. ✅ **`/compact` 注入は `claude -p --input-format stream-json` mode で効く。** 後続 turn の cache_creation / cache_read が baseline_1 と同じレベルまで戻り (= context が圧縮された)、かつ assistant は直前 3 trip の話題を要約できる (= 履歴は失われていない)。
2. ✅ **`--resume <session_id>` で別プロセスから session 履歴を引き継げる。** 新プロセスの最初の turn でも assistant が前プロセスでの会話を正しく要約。ただし prompt cache は別プロセスなので **cache_creation がフル再構築** される (1 turn 分の cold 代を払う)。

これにより、本実装の方針 (親 #219 コメントスレッドで議論):

- **(B) `/compact` 注入** を**第一選択**にできる。kill/spawn 不要、プロセス維持、cache は 1 turn だけ再構築。
- **(A) `--resume` 再起動** は #221 (pool プロセス死亡時 on-demand fallback) でフォールバック経路として活かす。

## 実行コマンド

```sh
./scripts/poc-bwrap-pool-restart/run.sh --scenario both --baseline-turns 3
```

サンドボックス層 (`build-bwrap-args.sh`) は #218 と同一。`internal/runner/sandbox.go::buildBwrapArgs` の mount layout を踏襲しているので、本実装で sandbox.go を流用する前提とも整合する。

## 検証手順

### scenario=compact

1. `claude -p --input-format stream-json --output-format stream-json --session-id <S>` を bwrap 内で起動。
2. baseline 3 turn (`bwrap とは？` / `stream-json とは？` / `long-running pool とは？`) を流して context を作る。
3. `{"type":"user","message":{"role":"user","content":"/compact"}}` を stdin に注入。
4. `type=result` を待つ。
5. 後続 turn (`Summarize the 3 topics ...`) を流して usage / 応答内容を観測。

### scenario=resume

1. proc A を `--session-id <S>` で起動 → baseline 3 turn → stdin EOF で終了 (rc=0)。
2. 2 秒待機。
3. proc B を `--resume <S>` で起動 → 1 turn (`Summarize the 3 topics ...`) → 終了。
4. proc B の usage / 応答内容を観測。

## 観測結果

### Scenario compact: turn ごとの usage

| turn          | input | cache_creation | cache_read | output | cost_usd  | duration_ms | num_turns | stop_reason | 備考 |
|---------------|------:|---------------:|-----------:|-------:|----------:|------------:|----------:|-------------|------|
| baseline_1    | 6     | **16756**      | **18499**  | 184    | 0.1186    | 4674        | 1         | end_turn    | 初期 |
| baseline_2    | 6     | 453            | 35255      | 172    | 0.1434    | 5714        | 1         | end_turn    | cache に乗る |
| baseline_3    | 6     | 203            | 35708      | 180    | 0.1670    | 4996        | 1         | end_turn    | 同上 |
| **`/compact`**| 0     | 0              | 0          | 0      | **0.2468**| **24741**   | **0**     | **null**    | **特殊 result** |
| post_compact  | 6     | **17260**      | **18499**  | 176    | 0.3684    | 4269        | 1         | end_turn    | **baseline_1 と同等** |

確認できたこと:

- **`/compact` は特殊な result event を返す** (`num_turns=0`, `stop_reason=null`, `duration_ms=24741`, cost +$0.08)。通常 turn と区別が必要 → 本実装の閾値判定ロジックでは `num_turns=0` かつ `prompt == "/compact"` を「compact 完了」として扱えば良い。
- **post_compact の cache_creation/cache_read が baseline_1 と同じレベル (17260 / 18499)** に戻った。これは「圧縮後の新しい system prompt + 要約済み履歴」で cache を作り直したサイン。**context は実際に縮んでいる**。
- **assistant 応答内容**: post_compact で `bwrap` / `stream-json` / `long-running pool processes` の 3 トピックを正しく要約 → **会話履歴は失われていない**。

> 補足: `compact_invoke` turn の `assistant_text` は前 turn (`baseline_3`) の出力が echo されているように見えるが、これは driver 側が「直近の assistant event」をスナップショットに含めているため (compact 自身は assistant text を発しないので、最後に観測した assistant text が残る)。result event 自体の値 (`num_turns=0` 等) で compact を判定すれば誤判定はしない。

### Scenario resume: proc A 末尾 → proc B 先頭

| metric                       | proc A baseline_3 (last) | proc B resumed (first) | 差分                          |
|------------------------------|-------------------------:|-----------------------:|-------------------------------|
| input_tokens                 | 6                        | 6                      | 同等                          |
| cache_creation_input_tokens  | 195                      | **17731**              | **再構築** (新プロセス起動で再 build) |
| cache_read_input_tokens      | 35607                    | **18489**              | 約半減 (cache を作り直したぶん read 量が減る) |
| output_tokens                | 213                      | 129                    | 内容差                        |
| total_cost_usd               | 0.1670                   | **0.1233**             | proc B 単独 cost              |
| duration_ms                  | 5486                     | 3688                   | —                             |

確認できたこと:

- proc B の **session_id は proc A と完全一致** (`3ffde9e8-...`)。`--resume` で session_id を維持する claude CLI 仕様通り。
- proc B の **assistant 応答**: 3 トピックを正しく要約 → **proc A の会話履歴を引き継いだ**。
- proc B の **cache_creation が 17731**: 新プロセスなので prompt cache は別物。`--resume` で履歴は引き継ぐが server-side prompt cache はプロセス境界を越えない (= 1 turn 分の cold 代を払う)。
- exit_code = 0 (proc A / B どちらも正常終了)。

### Hook 集計 (両シナリオ合算; `hooks.log`)

| hook               | fires |
|--------------------|------:|
| InstructionsLoaded | 40    |
| SessionStart       | **4** |
| UserPromptSubmit   | **8** |
| Stop               | **8** |
| SessionEnd         | **3** |

- **SessionStart 4 = compact (1) + resume_a (1) + resume_b (1) + ??? 1**: `/compact` 自身も内部で session 再初期化を伴う (`stream-json` raw output 内に `type=system,subtype=init` が 5 件あったことと整合)。本実装ではこの「compact による再初期化」を hook 集計時に区別する必要がある可能性。
- **Stop = 8 = baseline_1+2+3 (3) + compact (1) + post_compact (1) + proc_a_baseline_1+2+3 (3) + proc_b_resumed (1) = 9** にならず 8 なのは、`/compact` turn が Stop hook を発火しない (or 1 回しか発火しない) ためと推測 → 本実装の「閾値判定後の動作観測」では Stop 件数で turn 数を数えないこと。
- **SessionEnd = 3**: compact (1) + resume_a (1) + resume_b (1) → SessionEnd は process 終了時にのみ発火、compact 中間処理では発火しない。これは安全。

## 本実装への示唆

### 採用設計 (B) — `/compact` 注入

```
[claude-pool process (long-running)]
  ↓ turn N の result.usage 受信
[PoolManager]
  累積 token counter 更新
  ↓ 閾値 (SYMPHONY_POOL_RESTART_THRESHOLD_TOKENS, default 150K) 超え検知
  ↓
  次 mention 到着前 (preemptive) または mention 到着時 (lazy):
    stdin に {"type":"user","message":{"role":"user","content":"/compact"}} を 1 行注入
  ↓
  特殊 result (num_turns=0) を待機 (実測 ~25 秒)
  ↓
  counter リセット → 通常運用継続
```

### 留意点 / 本実装で気を付けること

- **compact の duration_ms ~25 秒**: mention レイテンシに直接乗ると体感が悪い。閾値到達検知後、**次 mention 到着前に preemptive に compact を走らせる**設計 (preemptive vs lazy は #220 で議論) が望ましい。
- **compact 中 mention の取り扱い**: claude プロセスは 1 turn 単位逐次処理なので、compact 進行中に mention が来た場合は **キューに積んで待たせる** が自然。on-demand fallback 発動の条件は #221 で議論 (タイムアウト N 秒、デフォルト 30 秒くらいが安全)。
- **compact 後の最初の turn は cache_creation がフル発生**: post_compact turn の cost が 0.368 と前 turn から +0.20 増えている (cache rebuild 込み)。**1 turn だけ実質「再起動相当」の cost** を払うが、kill/spawn の bwrap 起動コスト (実測 ~400ms) は不要。
- **counter リセット方針**: compact 直後の usage を baseline として再採点する (= リセットして OK)。本 PoC で compact 後の cache_read が 18499 まで縮んだことが確認できたので、ゼロ起算ループには陥らない。
- **`/compact` の result 判定**: `result.num_turns == 0 && result.stop_reason == null` を「compact 完了」として扱う。assistant_text は当該 result には載らないので、`type=assistant` event を待たない実装にする。

### `--resume` の役割 (#221 fallback として残す)

- pool プロセスが何らかの理由で死亡したとき、`--resume <session_id>` で別プロセスを spawn すれば**履歴を引き継いだまま再開**できる。
- 1 turn 分の cache_creation コスト (~$0.12) を払うが、会話は中断されない。
- 本 PoC で `--resume` が確実に動くことを確認できたので、#221 の fallback ロジックは安全に組める。

## 親 #216 POC / #218 POC との比較

| 観測項目                              | 親 #216 POC | #218 POC | **#219 確認 PoC** |
|---------------------------------------|-------------|----------|--------------------|
| 同一プロセス複数 turn                  | ✅          | ✅       | ✅                 |
| bwrap + Symphony hooks 同居           | ❌          | ✅       | ✅                 |
| 10 分 idle 後の応答                   | ❌          | ✅       | ❌ (本 PoC スコープ外) |
| **`/compact` 注入の挙動**             | ❌          | ❌       | **✅**             |
| **`--resume` 後の usage 挙動**        | ❌          | ❌       | **✅**             |
| **`/compact` で context が実際に縮むか** | ❌        | ❌       | **✅ 確認**        |

## 留意点 / 制約

- 本 PoC は synthetic worktree (`/tmp/poc219-restart-.../worktree` の最小 git repo) を rw-bind した。実 issue worktree そのものではない (= #218 と同じ制約)。
- baseline turn の prompt は context を作るための合成 prompt (bwrap / stream-json / pool の説明)。実 Symphony bot 経路の `gh issue comment` 等の action 系 prompt では発火する hook が異なる (今回は record-action.sh の action 検出は発火しない)。
- claude version: 2.1.145 (system/init event より)。
- model: `claude-opus-4-7[1m]` (system/init event より)。

## 成果物

- `scripts/poc-bwrap-pool-restart/run.sh` — entry point (scenario 切替 + worktree 作成 + bwrap 引数組み立て + driver 呼び出し)
- `scripts/poc-bwrap-pool-restart/build-bwrap-args.sh` — #218 と同一 (sandbox.go の mount layout 移植)
- `scripts/poc-bwrap-pool-restart/driver.py` — 2 シナリオ (compact / resume) を実装。stream-json 双方向 I/O、usage スナップショット、summary.json 出力
- `scripts/poc-bwrap-pool-restart/RESULT.md` — 本ファイル

実行時 artifacts (本 PoC 実行 `20260521T185851` の場合):

- `/tmp/poc219-restart-20260521T185851-3244471/driver/summary.json` — 全 turn の usage を含む summary
- `/tmp/poc219-restart-20260521T185851-3244471/driver/compact-raw-output.jsonl`
- `/tmp/poc219-restart-20260521T185851-3244471/driver/resume_a-raw-output.jsonl`
- `/tmp/poc219-restart-20260521T185851-3244471/driver/resume_b-raw-output.jsonl`
- `/tmp/poc219-restart-20260521T185851-3244471/hooks.log`

## Refs

- 親 #216 — Decision Log
- 親 #216 first comment — 元要望全文
- #218 — bwrap 内 long-running claude pool POC (本 PoC のサンドボックス層を踏襲)

Refs: #216, #219
