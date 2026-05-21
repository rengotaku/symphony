#!/usr/bin/env python3
"""Issue #220 派生 PoC driver.

「pool destroy 時の SessionEnd hook 完了 wait は何をシグナルにすべきか」を
観測するための driver。検証する終了戦略:

  - stdin_close: claude の stdin を close する（EOF）→ graceful shutdown
  - sigterm   : claude プロセスに SIGTERM を送る（bwrap 越し）
  - sigkill   : SIGKILL を送る（hook が走らないことを確認する negative case）

各戦略について、以下のタイムスタンプを記録する:

  t_baseline_done : baseline turn 完了時刻
  t_term_sent     : 終了シグナル送信時刻
  t_sessionend    : hooks.log に "SessionEnd" 行が現れた時刻（無ければ null）
  t_proc_exit     : claude プロセスが exit した時刻
  t_close_done    : driver 側の close 処理完了時刻

これにより:

  - SessionEnd hook が SIGTERM/EOF で発火するか
  - SessionEnd が proc exit より前か後か
  - proc exit 待ちで「hook 完了を待った」と言えるか

を判定する。

呼び出し:
  driver.py --bwrap-args-file ... --hooks-log ... --outdir ...
            --strategy {stdin_close,sigterm,sigkill,all}
            [--baseline-turns N]
"""

from __future__ import annotations

import argparse
import json
import os
import shlex
import signal
import subprocess
import sys
import threading
import time
import uuid
from pathlib import Path


def now_ms() -> float:
    return time.time() * 1000.0


BASELINE_PROMPTS = [
    "Briefly describe (3 sentences) what bwrap is and why it is used.",
    "Briefly describe (3 sentences) what stream-json mode means for claude -p.",
]


class HookLogWatcher:
    """Tails the hooks.log file in a background thread and records the
    timestamp at which each hook event line first appears."""

    def __init__(self, path: Path) -> None:
        self.path = path
        self.events: list[dict] = []
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._run, daemon=True)
        # Start from current file end so we only see events after start().
        try:
            self._start_offset = path.stat().st_size
        except FileNotFoundError:
            self._start_offset = 0

    def start(self) -> None:
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        self._thread.join(timeout=2.0)

    def _run(self) -> None:
        offset = self._start_offset
        while not self._stop.is_set():
            try:
                size = self.path.stat().st_size
            except FileNotFoundError:
                time.sleep(0.05)
                continue
            if size <= offset:
                time.sleep(0.02)
                continue
            with self.path.open("rb") as f:
                f.seek(offset)
                chunk = f.read(size - offset)
                offset = size
            for raw_line in chunk.split(b"\n"):
                if not raw_line.strip():
                    continue
                try:
                    obj = json.loads(raw_line.decode("utf-8", errors="replace"))
                except json.JSONDecodeError:
                    continue
                obj["__observed_ts_ms"] = now_ms()
                self.events.append(obj)

    def first_event(self, hook_name: str) -> dict | None:
        for ev in self.events:
            if ev.get("hook") == hook_name:
                return ev
        return None


class BwrappedClaude:
    def __init__(
        self,
        *,
        bwrap_args: list[str],
        session_id: str,
        outdir: Path,
        label: str,
    ):
        self.label = label
        self.outdir = outdir
        self.raw_out = outdir / f"{label}-raw-output.jsonl"
        self.raw_err = outdir / f"{label}-raw-stderr.log"
        self.session_id = session_id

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
            start_new_session=True,  # so we can signal the process group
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

    def _read_stderr(self) -> None:
        with self.raw_err.open("w") as raw:
            for raw_line in self.proc.stderr:  # type: ignore[union-attr]
                line = raw_line.decode("utf-8", errors="replace")
                raw.write(line)
                raw.flush()

    def send(self, text: str) -> None:
        msg = {"type": "user", "message": {"role": "user", "content": text}}
        line = json.dumps(msg, ensure_ascii=False) + "\n"
        print(f"\n[{self.label}/send] {text[:200]}")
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
            time.sleep(0.05)
        return None

    def alive(self) -> bool:
        return self.proc.poll() is None

    def send_signal_to_group(self, sig: int) -> None:
        """Send signal to the entire process group (bwrap + claude)."""
        try:
            os.killpg(self.proc.pid, sig)
        except ProcessLookupError:
            pass

    def close_stdin(self) -> None:
        if self.proc.stdin:
            try:
                self.proc.stdin.close()
            except BrokenPipeError:
                pass

    def wait_exit(self, timeout_s: float) -> tuple[int | None, float]:
        """Wait for process to exit. Returns (exit_code, t_exit_ms)."""
        deadline = time.time() + timeout_s
        while time.time() < deadline:
            if not self.alive():
                return self.proc.returncode, now_ms()
            time.sleep(0.01)
        return None, now_ms()


def run_baseline(cp: BwrappedClaude, baseline_turns: int) -> list[dict]:
    turns: list[dict] = []
    for i, prompt in enumerate(BASELINE_PROMPTS[:baseline_turns], start=1):
        t0 = now_ms()
        cp.send(prompt)
        result = cp.wait_for_result(timeout_s=180)
        t1 = now_ms()
        turns.append(
            {
                "turn": i,
                "prompt": prompt[:80],
                "elapsed_ms": t1 - t0,
                "is_error": (result or {}).get("is_error"),
                "session_id": (result or {}).get("session_id"),
            }
        )
        if not result or result.get("is_error"):
            sys.stderr.write(f"[baseline] turn {i} failed, aborting\n")
            break
    return turns


def run_strategy(
    *,
    strategy: str,
    bwrap_args: list[str],
    outdir: Path,
    hooks_log: Path,
    baseline_turns: int,
    sigterm_grace_s: float,
) -> dict:
    print(f"\n=== strategy: {strategy} ===")
    sid = str(uuid.uuid4())

    watcher = HookLogWatcher(hooks_log)
    watcher.start()

    cp = BwrappedClaude(
        bwrap_args=bwrap_args, session_id=sid, outdir=outdir, label=strategy
    )

    baselines = run_baseline(cp, baseline_turns)
    t_baseline_done = now_ms()

    # Capture hook events seen up to this point (used to filter SessionEnd-on-shutdown)
    hooks_before_term = list(watcher.events)
    hooks_before_count = len(hooks_before_term)

    # === Termination ===
    t_term_sent = now_ms()
    forced_kill_after_grace = False
    if strategy == "stdin_close":
        print(f"[{strategy}] closing stdin")
        cp.close_stdin()
    elif strategy == "sigterm":
        print(f"[{strategy}] sending SIGTERM to process group")
        cp.send_signal_to_group(signal.SIGTERM)
    elif strategy == "sigterm_then_kill":
        print(
            f"[{strategy}] sending SIGTERM, waiting up to {sigterm_grace_s}s, "
            f"then SIGKILL if still alive"
        )
        cp.send_signal_to_group(signal.SIGTERM)
        deadline = time.time() + sigterm_grace_s
        while time.time() < deadline and cp.alive():
            time.sleep(0.05)
        if cp.alive():
            print(f"[{strategy}] grace expired, sending SIGKILL")
            cp.send_signal_to_group(signal.SIGKILL)
            forced_kill_after_grace = True
    elif strategy == "sigkill":
        print(f"[{strategy}] sending SIGKILL immediately")
        cp.send_signal_to_group(signal.SIGKILL)
    else:
        raise ValueError(f"unknown strategy: {strategy}")

    rc, t_proc_exit = cp.wait_exit(timeout_s=60.0)
    t_close_done = now_ms()

    # Give hook watcher a moment to drain any post-exit hook writes.
    time.sleep(1.5)
    watcher.stop()

    # === Pick out the SessionEnd / Stop events that fired after termination ===
    new_events = watcher.events[hooks_before_count:]
    sessionend_ev = next(
        (ev for ev in new_events if ev.get("hook") == "SessionEnd"), None
    )
    stop_ev_after_term = next(
        (ev for ev in new_events if ev.get("hook") == "Stop"), None
    )

    # Read stderr tail (last ~30 lines) for shutdown messages
    stderr_tail = ""
    try:
        with cp.raw_err.open("r") as f:
            lines = f.readlines()[-30:]
            stderr_tail = "".join(lines)
    except FileNotFoundError:
        pass

    return {
        "strategy": strategy,
        "session_id": sid,
        "baseline_turns": baselines,
        "timestamps_ms": {
            "spawn": cp.start_ts,
            "first_event": cp.first_event_ts,
            "baseline_done": t_baseline_done,
            "term_sent": t_term_sent,
            "sessionend_in_log": (sessionend_ev or {}).get("__observed_ts_ms"),
            "proc_exit": t_proc_exit,
            "close_done": t_close_done,
        },
        "deltas_ms": {
            "term_to_sessionend": (
                sessionend_ev["__observed_ts_ms"] - t_term_sent
                if sessionend_ev
                else None
            ),
            "term_to_proc_exit": t_proc_exit - t_term_sent if t_proc_exit else None,
            "sessionend_to_proc_exit": (
                t_proc_exit - sessionend_ev["__observed_ts_ms"]
                if sessionend_ev and t_proc_exit
                else None
            ),
        },
        "exit_code": rc,
        "forced_kill_after_grace": forced_kill_after_grace,
        "sessionend_fired": sessionend_ev is not None,
        "sessionend_event": sessionend_ev,
        "stop_event_after_term": stop_ev_after_term,
        "new_hook_events_count": len(new_events),
        "new_hook_event_names": [ev.get("hook") for ev in new_events],
        "stderr_tail": stderr_tail,
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bwrap-args-file", required=True)
    ap.add_argument("--worktree", required=True)
    ap.add_argument("--hooks-log", required=True)
    ap.add_argument("--action-log", required=True)
    ap.add_argument("--no-action-flag", required=True)
    ap.add_argument("--outdir", required=True)
    ap.add_argument(
        "--strategy",
        choices=["stdin_close", "sigterm", "sigterm_then_kill", "sigkill", "all"],
        default="all",
    )
    ap.add_argument("--baseline-turns", type=int, default=2)
    ap.add_argument("--sigterm-grace-s", type=float, default=10.0)
    args = ap.parse_args()

    outdir = Path(args.outdir)
    outdir.mkdir(parents=True, exist_ok=True)
    hooks_log = Path(args.hooks_log)

    bwrap_args = [
        ln for ln in Path(args.bwrap_args_file).read_text().splitlines() if ln
    ]

    if args.strategy == "all":
        strategies = ["stdin_close", "sigterm_then_kill", "sigkill"]
    else:
        strategies = [args.strategy]

    results: dict = {"strategies": {}}
    for s in strategies:
        results["strategies"][s] = run_strategy(
            strategy=s,
            bwrap_args=bwrap_args,
            outdir=outdir,
            hooks_log=hooks_log,
            baseline_turns=args.baseline_turns,
            sigterm_grace_s=args.sigterm_grace_s,
        )

    summary_path = outdir / "summary.json"
    summary_path.write_text(json.dumps(results, indent=2, ensure_ascii=False))
    print("\n===== summary =====")
    print(json.dumps(results, indent=2, ensure_ascii=False))
    print(f"\nwrote: {summary_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
