#!/usr/bin/env python3
"""Issue #219 確認 PoC driver.

2 シナリオの動作観測:

  1. compact — 1 本の bwrap+claude に baseline turn を流したあと
                `/compact` を user message として注入し、後続 turn の
                usage / context を観測する。
                stream-json mode で `/compact` が解釈されるかを判定するのが
                主目的。

  2. resume  — proc A を `--session-id S` で起動 → baseline turn を流す
                → stdin EOF で終了 → proc B を `--resume S` で起動 →
                1 turn 流して usage を観測する。
                `--resume` 後の cache_read / input_tokens が proc A 末尾の
                値を維持するか、それともリセットされるかを観測する。

呼び出し:
  driver.py --worktree <dir> --bwrap-args-file <path> --hooks-log <path>
            --action-log <path> --no-action-flag <path> --outdir <path>
            --scenario {compact,resume,both}
            [--baseline-turns N]
"""

from __future__ import annotations

import argparse
import json
import os
import shlex
import subprocess
import sys
import threading
import time
import uuid
from pathlib import Path


def now_ms() -> float:
    return time.time() * 1000.0


# Baseline prompts that build up some real context. これらは「TURN_N_OK」と
# だけ返す合成 prompt より現実に近く、`/compact` や `--resume` の効果を
# usage 値で観測しやすくする。
BASELINE_PROMPTS = [
    "Briefly describe (3 sentences) what bwrap is and why it is used.",
    "Briefly describe (3 sentences) what stream-json mode means for claude -p.",
    "Briefly describe (3 sentences) why long-running pool processes are useful.",
]

POST_COMPACT_PROMPT = (
    "Summarize the 3 topics we have discussed so far in one short line each."
)

POST_RESUME_PROMPT = (
    "Summarize the 3 topics we have discussed so far in one short line each."
)


class BwrappedClaude:
    def __init__(
        self,
        *,
        bwrap_args: list[str],
        session_id: str | None = None,
        resume_session_id: str | None = None,
        outdir: Path,
        label: str,
    ):
        assert (session_id is None) ^ (resume_session_id is None), (
            "exactly one of session_id / resume_session_id required"
        )
        self.label = label
        self.outdir = outdir
        self.raw_out = outdir / f"{label}-raw-output.jsonl"
        self.raw_err = outdir / f"{label}-raw-stderr.log"

        claude_cmd = [
            "claude",
            "-p",
            "--input-format", "stream-json",
            "--output-format", "stream-json",
            "--verbose",
            "--include-partial-messages",
            "--replay-user-messages",
            "--dangerously-skip-permissions",
        ]
        if session_id is not None:
            claude_cmd += ["--session-id", session_id]
            self.session_id = session_id
        else:
            claude_cmd += ["--resume", resume_session_id]
            self.session_id = resume_session_id  # claude reuses the same id

        cmd = ["bwrap", *bwrap_args, "--", *claude_cmd]
        self.cmd = cmd
        sys.stderr.write(
            f"[{label}] spawn: {' '.join(shlex.quote(p) for p in cmd)}\n"
        )
        sys.stderr.flush()

        self.start_ts = now_ms()
        self.proc = subprocess.Popen(
            cmd,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            bufsize=0,
        )
        self.events: list[dict] = []
        self.first_event_ts: float | None = None
        self._stdout_thread = threading.Thread(target=self._read_stdout, daemon=True)
        self._stderr_thread = threading.Thread(target=self._read_stderr, daemon=True)
        self._stdout_thread.start()
        self._stderr_thread.start()

    def _read_stdout(self) -> None:
        with self.raw_out.open("w") as raw:
            for raw_line in self.proc.stdout:  # type: ignore[union-attr]
                line = raw_line.decode("utf-8", errors="replace").rstrip("\n")
                if not line:
                    continue
                raw.write(line + "\n")
                raw.flush()
                ts = now_ms()
                if self.first_event_ts is None:
                    self.first_event_ts = ts
                try:
                    obj = json.loads(line)
                except json.JSONDecodeError:
                    continue
                obj["__recv_ts"] = ts
                self.events.append(obj)
                self._on_event(obj)

    def _read_stderr(self) -> None:
        with self.raw_err.open("w") as raw:
            for raw_line in self.proc.stderr:  # type: ignore[union-attr]
                line = raw_line.decode("utf-8", errors="replace")
                raw.write(line)
                raw.flush()

    def _on_event(self, obj: dict) -> None:
        ev_type = obj.get("type", "?")
        if ev_type in ("system", "result"):
            short = json.dumps(
                {k: v for k, v in obj.items() if k != "__recv_ts"},
                ensure_ascii=False,
            )[:240]
            print(f"  [{self.label}/{ev_type}] {short}")
        elif ev_type == "assistant":
            msg = obj.get("message", {}) or {}
            content = msg.get("content", []) or []
            text_parts = [
                c.get("text", "")
                for c in content
                if isinstance(c, dict) and c.get("type") == "text"
            ]
            text = "".join(text_parts)
            if text:
                print(f"  [{self.label}/assistant] {text[:200]}")

    def send(self, text: str) -> None:
        msg = {"type": "user", "message": {"role": "user", "content": text}}
        line = json.dumps(msg, ensure_ascii=False) + "\n"
        print(f"\n[{self.label}/send] {text[:200]}")
        assert self.proc.stdin is not None
        try:
            self.proc.stdin.write(line.encode("utf-8"))
            self.proc.stdin.flush()
        except BrokenPipeError as e:
            sys.stderr.write(f"[{self.label}/send] BrokenPipe: {e}\n")
            raise

    def wait_for_result(self, timeout_s: float = 180.0) -> dict | None:
        deadline = time.time() + timeout_s
        last_seen = len(self.events)
        while time.time() < deadline:
            for ev in self.events[last_seen:]:
                if ev.get("type") == "result":
                    return ev
            last_seen = len(self.events)
            if not self.alive() and last_seen == len(self.events):
                # process died and no more events arriving
                time.sleep(0.2)
                if last_seen == len(self.events):
                    return None
            time.sleep(0.1)
        return None

    def alive(self) -> bool:
        return self.proc.poll() is None

    def close(self, kill: bool = False) -> int:
        if not kill and self.proc.stdin:
            try:
                self.proc.stdin.close()
            except BrokenPipeError:
                pass
        if kill:
            self.proc.kill()
        try:
            self.proc.wait(timeout=15)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()
        return self.proc.returncode or 0


def usage_snapshot(result: dict | None) -> dict:
    if not result:
        return {}
    u = result.get("usage") or {}
    return {
        "input_tokens": u.get("input_tokens"),
        "cache_creation_input_tokens": u.get("cache_creation_input_tokens"),
        "cache_read_input_tokens": u.get("cache_read_input_tokens"),
        "output_tokens": u.get("output_tokens"),
        "total_cost_usd": result.get("total_cost_usd"),
        "duration_ms": result.get("duration_ms"),
        "num_turns": result.get("num_turns"),
        "is_error": result.get("is_error"),
        "subtype": result.get("subtype"),
        "session_id": result.get("session_id"),
        "stop_reason": result.get("stop_reason"),
    }


def run_turn(cp: BwrappedClaude, prompt: str, label: str) -> dict:
    t0 = now_ms()
    cp.send(prompt)
    result = cp.wait_for_result(timeout_s=180)
    t1 = now_ms()
    snap = usage_snapshot(result)
    snap["turn_label"] = label
    snap["prompt"] = prompt
    snap["elapsed_ms"] = t1 - t0
    snap["ok"] = result is not None and not result.get("is_error", False)
    # capture assistant reply text (truncated) for sanity
    if result:
        # find the immediately preceding assistant event
        for ev in reversed(cp.events):
            if ev.get("type") == "assistant":
                msg = ev.get("message", {}) or {}
                content = msg.get("content", []) or []
                text_parts = [
                    c.get("text", "")
                    for c in content
                    if isinstance(c, dict) and c.get("type") == "text"
                ]
                snap["assistant_text"] = ("".join(text_parts))[:400]
                break
    return snap


def scenario_compact(
    *, bwrap_args: list[str], outdir: Path, baseline_turns: int
) -> dict:
    print("\n=== scenario: compact ===")
    sid = str(uuid.uuid4())
    cp = BwrappedClaude(
        bwrap_args=bwrap_args, session_id=sid, outdir=outdir, label="compact"
    )
    turns: list[dict] = []
    for i, prompt in enumerate(BASELINE_PROMPTS[:baseline_turns], start=1):
        snap = run_turn(cp, prompt, f"baseline_{i}")
        turns.append(snap)
        if not snap["ok"]:
            sys.stderr.write(f"[compact] baseline turn {i} failed, aborting\n")
            break

    # /compact 注入
    print("\n[compact] injecting `/compact` ...")
    compact_snap = run_turn(cp, "/compact", "compact_invoke")
    turns.append(compact_snap)

    if compact_snap["ok"]:
        # post-compact turn — does claude still remember the discussed topics?
        post_snap = run_turn(cp, POST_COMPACT_PROMPT, "post_compact")
        turns.append(post_snap)

    cp.close()

    return {
        "scenario": "compact",
        "session_id": sid,
        "turns": turns,
        "init_ms": (cp.first_event_ts or now_ms()) - cp.start_ts,
        "total_events": len(cp.events),
    }


def scenario_resume(
    *, bwrap_args: list[str], outdir: Path, baseline_turns: int
) -> dict:
    print("\n=== scenario: resume ===")
    sid = str(uuid.uuid4())

    # --- proc A ---
    cp_a = BwrappedClaude(
        bwrap_args=bwrap_args, session_id=sid, outdir=outdir, label="resume_a"
    )
    turns_a: list[dict] = []
    for i, prompt in enumerate(BASELINE_PROMPTS[:baseline_turns], start=1):
        snap = run_turn(cp_a, prompt, f"proc_a_baseline_{i}")
        turns_a.append(snap)
        if not snap["ok"]:
            sys.stderr.write(f"[resume_a] baseline turn {i} failed, aborting\n")
            break
    rc_a = cp_a.close()
    print(f"[resume_a] proc A exited rc={rc_a}")

    # short pause to ensure clean shutdown
    time.sleep(2.0)

    # --- proc B (--resume) ---
    cp_b = BwrappedClaude(
        bwrap_args=bwrap_args,
        resume_session_id=sid,
        outdir=outdir,
        label="resume_b",
    )
    turns_b: list[dict] = []
    snap_b = run_turn(cp_b, POST_RESUME_PROMPT, "proc_b_resumed")
    turns_b.append(snap_b)
    rc_b = cp_b.close()
    print(f"[resume_b] proc B exited rc={rc_b}")

    return {
        "scenario": "resume",
        "session_id": sid,
        "proc_a": {
            "turns": turns_a,
            "init_ms": (cp_a.first_event_ts or now_ms()) - cp_a.start_ts,
            "total_events": len(cp_a.events),
            "exit_code": rc_a,
        },
        "proc_b": {
            "turns": turns_b,
            "init_ms": (cp_b.first_event_ts or now_ms()) - cp_b.start_ts,
            "total_events": len(cp_b.events),
            "exit_code": rc_b,
        },
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bwrap-args-file", required=True)
    ap.add_argument("--worktree", required=True)
    ap.add_argument("--hooks-log", required=True)
    ap.add_argument("--action-log", required=True)
    ap.add_argument("--no-action-flag", required=True)
    ap.add_argument("--outdir", required=True)
    ap.add_argument("--scenario", choices=["compact", "resume", "both"], default="both")
    ap.add_argument("--baseline-turns", type=int, default=3)
    args = ap.parse_args()

    outdir = Path(args.outdir)
    outdir.mkdir(parents=True, exist_ok=True)

    bwrap_args = [
        ln for ln in Path(args.bwrap_args_file).read_text().splitlines() if ln
    ]

    results: dict = {"scenarios": {}}

    if args.scenario in ("compact", "both"):
        results["scenarios"]["compact"] = scenario_compact(
            bwrap_args=bwrap_args, outdir=outdir, baseline_turns=args.baseline_turns
        )

    if args.scenario in ("resume", "both"):
        results["scenarios"]["resume"] = scenario_resume(
            bwrap_args=bwrap_args, outdir=outdir, baseline_turns=args.baseline_turns
        )

    # hook counts
    hook_counts: dict[str, int] = {}
    try:
        for ln in Path(args.hooks_log).read_text().splitlines():
            if not ln.strip():
                continue
            try:
                obj = json.loads(ln)
            except json.JSONDecodeError:
                continue
            name = obj.get("hook", "?")
            hook_counts[name] = hook_counts.get(name, 0) + 1
    except FileNotFoundError:
        pass
    results["hook_counts"] = hook_counts

    summary_path = outdir / "summary.json"
    summary_path.write_text(json.dumps(results, indent=2, ensure_ascii=False))
    print("\n===== summary =====")
    print(json.dumps(results, indent=2, ensure_ascii=False))
    print(f"\nwrote: {summary_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
