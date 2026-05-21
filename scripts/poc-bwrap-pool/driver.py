#!/usr/bin/env python3
"""Issue #218 POC driver: bwrap 内で long-running claude を起動し、
stream-json で複数 turn を連続注入してログ・hooks 発火を観測する。

呼び出し:
  driver.py --worktree <dir> --bwrap-args-file <path> --hooks-log <path>
            --action-log <path> --no-action-flag <path>
            [--turns N] [--idle-seconds S]

出力:
  - /tmp/poc2-driver-<basename(cwd)>-<ts>/raw-output.jsonl
  - /tmp/poc2-driver-<basename(cwd)>-<ts>/raw-stderr.log
  - /tmp/poc2-driver-<basename(cwd)>-<ts>/summary.json
  - /tmp/poc2-driver-<basename(cwd)>-<ts>/pgrep-timeline.log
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


class BwrappedClaude:
    def __init__(
        self,
        *,
        bwrap_args: list[str],
        worktree: str,
        session_id: str,
        outdir: Path,
    ):
        self.session_id = session_id
        self.outdir = outdir
        self.raw_out = outdir / "raw-output.jsonl"
        self.raw_err = outdir / "raw-stderr.log"

        claude_cmd = [
            "claude",
            "-p",
            "--input-format", "stream-json",
            "--output-format", "stream-json",
            "--verbose",
            "--include-partial-messages",
            "--replay-user-messages",
            "--dangerously-skip-permissions",
            "--session-id", session_id,
        ]
        cmd = ["bwrap", *bwrap_args, "--", *claude_cmd]
        self.cmd = cmd
        sys.stderr.write(f"[spawn] {' '.join(shlex.quote(p) for p in cmd)}\n")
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
                    print(f"  [non-json] {line[:200]}")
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
            summary = json.dumps(
                {k: v for k, v in obj.items() if k != "__recv_ts"},
                ensure_ascii=False,
            )[:200]
            print(f"  [{ev_type}] {summary}")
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
                print(f"  [assistant] {text[:200]}")
        elif ev_type == "user":
            print("  [echo-user]")

    def send(self, text: str) -> None:
        msg = {"type": "user", "message": {"role": "user", "content": text}}
        line = json.dumps(msg, ensure_ascii=False) + "\n"
        print(f"\n[send] {line.strip()[:200]}")
        assert self.proc.stdin is not None
        self.proc.stdin.write(line.encode("utf-8"))
        self.proc.stdin.flush()

    def wait_for_result(self, timeout_s: float = 180.0) -> dict | None:
        deadline = time.time() + timeout_s
        last_seen = len(self.events)
        while time.time() < deadline:
            for ev in self.events[last_seen:]:
                if ev.get("type") == "result":
                    return ev
            last_seen = len(self.events)
            time.sleep(0.1)
        return None

    def alive(self) -> bool:
        return self.proc.poll() is None

    def close(self) -> None:
        if self.proc.stdin:
            try:
                self.proc.stdin.close()
            except BrokenPipeError:
                pass
        try:
            self.proc.wait(timeout=15)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()


def pgrep_bwrap_count() -> int:
    """Returns number of bwrap processes for this user."""
    res = subprocess.run(
        ["pgrep", "-u", str(os.getuid()), "-c", "-x", "bwrap"],
        capture_output=True, text=True,
    )
    out = (res.stdout or "0").strip()
    try:
        return int(out)
    except ValueError:
        return 0


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bwrap-args-file", required=True, help="bwrap args one-per-line")
    ap.add_argument("--worktree", required=True)
    ap.add_argument("--hooks-log", required=True)
    ap.add_argument("--action-log", required=True)
    ap.add_argument("--no-action-flag", required=True)
    ap.add_argument("--outdir", required=True)
    ap.add_argument("--turns", type=int, default=5)
    ap.add_argument("--idle-seconds", type=int, default=600,
                    help="seconds to idle between turn N and turn N+1 (default: 600 = 10 min)")
    ap.add_argument("--idle-after-turn", type=int, default=5,
                    help="insert the idle window after this turn (default: 5)")
    args = ap.parse_args()

    outdir = Path(args.outdir)
    outdir.mkdir(parents=True, exist_ok=True)

    bwrap_args = [
        ln for ln in Path(args.bwrap_args_file).read_text().splitlines() if ln
    ]

    pgrep_log = outdir / "pgrep-timeline.log"
    pgrep_log.write_text("")

    session_id = str(uuid.uuid4())
    cp = BwrappedClaude(
        bwrap_args=bwrap_args,
        worktree=args.worktree,
        session_id=session_id,
        outdir=outdir,
    )

    # background pgrep poller
    stop_poll = threading.Event()

    def poll_pgrep() -> None:
        with pgrep_log.open("a") as f:
            while not stop_poll.is_set():
                ts = time.strftime("%Y-%m-%dT%H:%M:%S")
                n = pgrep_bwrap_count()
                alive = cp.alive()
                f.write(f"{ts} bwrap_count={n} claude_alive={alive}\n")
                f.flush()
                stop_poll.wait(5.0)

    poller = threading.Thread(target=poll_pgrep, daemon=True)
    poller.start()

    prompts_base = [
        "Reply with exactly: TURN_1_OK. Nothing else.",
        "Reply with exactly: TURN_2_OK. Nothing else.",
        "Reply with exactly: TURN_3_OK. Nothing else.",
        "Reply with exactly: TURN_4_OK. Nothing else.",
        "Reply with exactly: TURN_5_OK. Nothing else.",
        "Reply with exactly: TURN_6_OK. Nothing else.",
    ]
    prompts = prompts_base[: args.turns]
    # When idle is requested, always append a POST_IDLE turn AFTER the idle
    # window so we can prove that the long-running pool still responds.
    if args.idle_seconds > 0 and args.idle_after_turn <= args.turns:
        prompts.append("Reply with exactly: POST_IDLE_OK. Nothing else.")

    turn_records: list[dict] = []
    idle_record: dict | None = None
    for i, prompt in enumerate(prompts, start=1):
        # insert idle window between turn (idle_after_turn) and the next turn
        if i == args.idle_after_turn + 1 and args.idle_seconds > 0:
            idle_start = now_ms()
            sys.stderr.write(
                f"[idle] sleeping {args.idle_seconds}s after turn {args.idle_after_turn}...\n"
            )
            sys.stderr.flush()
            t_remaining = args.idle_seconds
            while t_remaining > 0 and cp.alive():
                step = min(30, t_remaining)
                time.sleep(step)
                t_remaining -= step
            idle_record = {
                "after_turn": args.idle_after_turn,
                "requested_seconds": args.idle_seconds,
                "actual_ms": now_ms() - idle_start,
                "claude_alive_after_idle": cp.alive(),
            }
            sys.stderr.write(f"[idle] done. claude_alive={cp.alive()}\n")
            sys.stderr.flush()

        if not cp.alive():
            sys.stderr.write(f"[abort] claude died before turn {i}\n")
            break

        t0 = now_ms()
        cp.send(prompt)
        result = cp.wait_for_result(timeout_s=180)
        t1 = now_ms()
        rec = {
            "turn": i,
            "prompt": prompt,
            "ok": result is not None,
            "elapsed_ms": t1 - t0,
        }
        if result:
            rec["result_session_id"] = result.get("session_id")
            rec["result_subtype"] = result.get("subtype")
        turn_records.append(rec)
        if not result:
            sys.stderr.write(f"[timeout] turn {i} did not complete\n")
            break

    cp.close()
    stop_poll.set()
    poller.join(timeout=2)

    end_ts = now_ms()
    init_ms = (cp.first_event_ts or end_ts) - cp.start_ts

    # event type histogram
    type_counts: dict[str, int] = {}
    for ev in cp.events:
        type_counts[ev.get("type", "?")] = type_counts.get(ev.get("type", "?"), 0) + 1

    # hook fire counts from /tmp/poc2-hooks.log (one JSON line per fire)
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

    action_log_content = ""
    no_action_flag_content = ""
    try:
        action_log_content = Path(args.action_log).read_text()
    except FileNotFoundError:
        pass
    try:
        no_action_flag_content = Path(args.no_action_flag).read_text()
    except FileNotFoundError:
        pass

    summary = {
        "session_id": session_id,
        "init_ms": init_ms,
        "total_events": len(cp.events),
        "turns": turn_records,
        "idle": idle_record,
        "event_type_counts": type_counts,
        "hook_counts": hook_counts,
        "action_log_lines": len([l for l in action_log_content.splitlines() if l.strip()]),
        "no_action_flag": no_action_flag_content.strip(),
        "outdir": str(outdir),
    }
    (outdir / "summary.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False))
    print(json.dumps(summary, indent=2, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(main())
