# Issue #221 派生 PoC: pool 異常死後の `--resume` による session 継続性

## 結論

1. ✅ **user message は claude が受け取った時点で即 session jsonl に永続化される。** mention を送った直後に SIGKILL しても、`--resume <sn>` で起動した別プロセスは「直前の user prompt の全文」を文脈として持つ。
2. ❌ **assistant message (最終 turn 出力) は SIGKILL では永続化されない。** assistant の result event が claude から発火した直後に SIGKILL しても、jsonl にはまだ書かれていない (1s wait しても観測されず)。**partial かどうかに関わらず、SIGKILL を挟むと当該 turn の assistant 出力はロスト**。
3. ✅ **`--resume` は当該 session に対して常に成功した** (session jsonl ファイルが存在する限り)。
4. 🔍 **claude `--resume` は「未応答の user message が末尾にある」と判断すると自動で `"Continue from where you left off."` を user message として inject する。** assistant は `"No response requested."` 等で返す。fallback 側は **元の mention prompt を改めて投入する必要がある**（resume だけでは killed turn は再生成されない）。
5. ✅ **SIGTERM (graceful) では `last-prompt` 行が追加で書き込まれる** が、assistant 本文は依然として永続化されない (SIGKILL と同じ挙動)。
6. 🔍 **stdin EOF は kill にならない**。claude は当該 turn を最後まで生成して exit code 0 で終了する → 「stdin EOF で mid-turn 中断」は実現不可能（poke できるのは shutdown シグナルのみ）。

## 実行コマンド

```sh
./scripts/poc-pool-session-resume-after-kill/run.sh --strategy all --sigterm-grace-s 10
```

サンドボックス層 (`build-bwrap-args.sh`) は #218 / #219 / #220 と同一の mount layout を踏襲。

## 検証手順

各 strategy について:

1. bwrap 内で `claude -p --input-format stream-json --output-format stream-json --session-id <S>` を起動
2. baseline turn (短い prompt → "ack-turn-1") を流して session jsonl を成立させる
3. 2nd turn ("Linux process group を 8 文で説明 → POC_END_MARKER") を投入
4. 各戦略のタイミングで終了処理:
   - `kill_before_any_turn` — spawn 直後に SIGKILL (negative case)
   - `sigkill_mid_partial` — 2nd turn の最初の `stream_event` 受信 → 500ms 待機 → SIGKILL
   - `sigterm_mid_partial` — 同上、ただし SIGTERM (10s grace → 残れば SIGKILL)
   - `stdin_close_mid_partial` — 同上、ただし stdin EOF
   - `sigkill_after_complete` — 2nd turn の `result` event 受信完了 → SIGKILL (クリーン baseline)
5. `~/.claude/projects/<encoded>/<sn>.jsonl` の line count / 末尾行 type を kill 直後 (+1s) に snapshot
6. 別 bwrap で `claude --resume <sn>` を起動し、`"What was my single most recent user message?"` を投げる
7. 応答に SECOND_TURN_PROMPT の特徴語が含まれるか (= claude が 2nd turn を覚えているか) を判定

## 観測結果

### 1 ラン分の数値 (`/tmp/poc221-resume-20260521T220018-3411582/driver/summary.json`)

| strategy | exit_code | partial assist chars (stream) | snap_after_kill lines | last_line_type | resume_ok | resume が 2nd turn を覚えていたか |
|---|---:|---:|---:|---|:---:|:---:|
| `kill_before_any_turn` | -9 | 0 | _(no file)_ | — | n/a | n/a |
| `sigkill_mid_partial` | -9 | 1 | 11 | `attachment` (deferred_tools_delta) | ✅ | ✅ |
| `sigterm_mid_partial` | -15 | 105 | 12 | `last-prompt` | ✅ | ✅ |
| `stdin_close_mid_partial` | 0 | 1237 | 13 | `last-prompt` | ✅ | ✅ |
| `sigkill_after_complete` | -9 | 1128 | 11 | `attachment` (deferred_tools_delta) | ✅ | ✅ |

### session jsonl の中身 (`sigkill_mid_partial` の resume 完了後)

```
 1. queue-operation
 2. queue-operation
 3. user             "Reply with exactly: 'ack-turn-1'. Nothing else."
 4. attachment       deferred_tools_delta
 5. attachment       skill_listing
 6. assistant        "ack-turn-1"            ← baseline turn 完了
 7. queue-operation
 8. queue-operation
 9. system
10. user             "Please describe in 8 sentences (no fewer) what a Linux process group is, why setpgid() is used by shells, and what happens when SIGTERM is sent to a process group. …" (230 chars 全文)
11. attachment       deferred_tools_delta
                                                ← SIGKILL ここ (snap_after_kill = 11 行)
                                                  2nd turn の assistant message は無い
12. queue-operation
13. queue-operation
14. user             "Continue from where you left off."   ← --resume が自動 inject
15. assistant        "No response requested."
16. user             "What was my single most recent user message in this conversation? …"
17. assistant        "Please describe in 8 sentences (no fewer) what a Linux process END."  ← 2nd turn を覚えている
18. last-prompt      …
```

### 重要な観察

- **user prompt は受信即書き込み**: 1 char の stream で SIGKILL しても、jsonl の line 10 に full 230 chars の prompt が persisted。
- **assistant message の永続化は SIGKILL より遅い**: `sigkill_after_complete` で result event 受信後に SIGKILL → 1s wait → snapshot しても 11 行のまま (2nd turn の assistant 出力は未書込)。**claude は result event 発火と jsonl assistant 行書込を非同期に行っている**。
- **SIGTERM は `last-prompt` 1 行を追加**: graceful shutdown 経路では「中断時の最後の user prompt」を別レコードとして書き出す。ただし assistant 本文は SIGTERM でも永続化されない (50ms grace では足りない)。
- **stdin EOF は kill ではない**: claude は 2nd turn を最後まで生成して exit 0 で終了する。pool プロセスを「mid-turn で停める」手段としては stdin EOF は使えない。
- **`--resume` の auto-inject** (`"Continue from where you left off."`) は claude がそのターンの応答を生成しなくて済むよう内部処理する (`assistant: "No response requested."`)。**fallback 側で元 mention を改めて submit しないと、その mention は永久に応答されない**。

## 本実装 (#221) への示唆

### Decision: --resume ベースの fallback は VIABLE

セッション継続性の懸念 (親 issue でのネック #1) は次のように決着できる:

- pool プロセスが mention 処理中に死亡 → ❌ 当該 mention の assistant 応答は **必ずロスト** (SIGKILL でも SIGTERM でも)
- fallback 経路は **`--resume <sn>` で起動 + 元 mention prompt を再 submit** する必要がある
- user 体感: 「pool が死んだので少し遅れた」だが、応答は得られる。**会話履歴は user message 単位では失われない**。

### fallback の具体的フロー (#221 実装案)

```go
// pool が dead と判定された時の fallback
func fallbackOnDemand(ctx context.Context, k poolKey, mention Mention) (Response, error) {
    // 1. bwrap+claude を on-demand で起動 (--resume <session_id>)
    //    -p / single-shot で良い (現状の on-demand 経路と同じ)
    //    --resume が "Continue from where you left off." を自動 inject するが
    //    その応答は "No response requested." 等なので無視できる。
    //
    // 2. mention.prompt を stdin に流す (現状の on-demand 経路と同じ)
    //
    // 3. result event を待って response として返す
    //
    // 4. 同時に裏で新規 pool を warm (#221 DoD)
    //    -> 次の mention は warm された pool で受ける
}
```

### 留意点

- **必ず元 mention prompt を再 submit する**: `--resume` だけだと claude は "No response requested." と返してきて、本来期待する応答が得られない。dispatcher 側で「resume の直後に必ず元の prompt を流す」契約にする。
- **race window は 1s 以上**: assistant 行が jsonl に書き出される前に SIGKILL すると消える。pool が「assistant message を吐き切ったが exit 前」のタイミングで OOM 等で殺された場合も同様にロスト。「SIGTERM → 数秒 wait → SIGKILL」の destroy 経路 (#220 で採用) を fallback でも踏襲する余地はあるが、**ロスト前提で fallback で再生成する設計の方がシンプル**。
- **circuit breaker の判定との関係**: 「pool が死んだ → 元の mention は fallback で正常に応答が返る」という流れだと、breaker のカウンタは「fallback 発動回数」を increment するべきで、「fallback 中の応答失敗」では無い。fallback も失敗するなら別の重大障害なので breaker をかけてもよい。

### 親 #216 / #221 への報告事項

> #221 ネック (1) の検証: session_id 永続化レースは「user message 単位では永続化される、assistant 単位ではロストする」。fallback で `--resume + 元 mention 再 submit` する設計を採れば中断 turn の応答も再生成できる。**親 #216 で議論が必要だった「killed turn の応答を再投入するか / 新規セッションでやり直すか」は前者で決着可能**。

## 留意点 / 制約

- 本 PoC は synthetic worktree (`/tmp/poc221-resume-.../worktree` の最小 git repo) を rw-bind した (#218 / #219 / #220 と同じ制約)。
- baseline 1 turn + 2nd turn のみで session 構築。長時間の compact 後 session で同じ挙動になるかは別途検証 (#219 PoC で compact 経由は確認済)。
- claude version は system/init event から確認 (本 PoC 実行時: 2.1.145 系)。
- 1 ラン分のみ。flaky 検出には複数回 + 異なる prompt サイズで再現確認するのが望ましい。

## 親 #216 PoC / #218 / #219 / #220 PoC との比較

| 観測項目 | #218 PoC | #219 PoC | #220 PoC | **本 PoC** |
|---|:---:|:---:|:---:|:---:|
| 同一プロセス複数 turn | ✅ | ✅ | ✅ | ✅ |
| bwrap + Symphony hooks 同居 | ✅ | ✅ | ✅ | ✅ |
| `/compact` 注入 | ❌ | ✅ | ❌ | ❌ |
| `--resume` 後の usage 挙動 | ❌ | ✅ | ❌ | △ (継続性のみ) |
| SIGTERM → SessionEnd 発火 | ❌ | ❌ | ✅ | ❌ |
| **kill 中の session jsonl 永続化粒度** | ❌ | ❌ | ❌ | **✅ 確認** |
| **kill 後の `--resume` 動作** | ❌ | ❌ | ❌ | **✅ 確認** |
| **resume の自動 "Continue" inject** | ❌ | ❌ | ❌ | **✅ 確認** |

## 成果物

- `scripts/poc-pool-session-resume-after-kill/run.sh` — entry point
- `scripts/poc-pool-session-resume-after-kill/build-bwrap-args.sh` — bwrap 引数 (#218 系統)
- `scripts/poc-pool-session-resume-after-kill/driver.py` — 5 strategy の検証 driver
- `scripts/poc-pool-session-resume-after-kill/RESULT.md` — 本ファイル

実行時 artifacts (1 ラン分):

- `/tmp/poc221-resume-<STAMP>-<PID>/driver/summary.json`
- `/tmp/poc221-resume-<STAMP>-<PID>/driver/*-raw-output.jsonl`
- `/tmp/poc221-resume-<STAMP>-<PID>/driver/*-raw-stderr.log`
- `~/.claude/projects/<encoded-worktree>/<session_id>.jsonl`

## Refs

- 親 #216 — Decision Log
- #221 — pool プロセス異常死時の on-demand fallback (本 PoC のターゲット)
- #218 — bwrap 内 long-running claude pool POC (本 PoC のサンドボックス層を踏襲)
- #219 — `/compact` 注入 + `--resume` 再起動 PoC (本 PoC の driver 構造を踏襲)
- #220 — pool eviction / destroy 戦略 (SIGTERM→SIGKILL 経路は本 PoC でも前提)

Refs: #216, #221
