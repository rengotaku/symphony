#!/usr/bin/env python3
"""Issue #221 派生 PoC driver.

「pool プロセスが mention 処理途中で異常死した場合、同じ session_id で
--resume すれば直前の会話履歴は復元できるか？ kill されたタイミングで
session jsonl にどこまで永続化されているか？」を観測する driver。

検証する終了戦略:

  kill_before_any_turn       : spawn 直後に SIGKILL (turn 未実行)
  sigkill_mid_partial        : 2nd turn の最初の stream_event 受信時に SIGKILL
  sigterm_mid_partial        : 2nd turn の最初の stream_event 受信時に SIGTERM
  stdin_close_mid_partial    : 2nd turn の最初の stream_event 受信時に stdin EOF
  sigkill_after_complete     : 2nd turn 完了 (result イベント) 後に SIGKILL

各戦略について以下を計測する:

  - kill 前後の session jsonl のサイズ・行数・末尾行
  - kill 後の resume プロセス起動成否
  - resume プロセスへ "What was my previous question?" を投げた応答
    （直前の prompt を覚えていれば永続化されている）
  - 2nd turn の partial assistant content（claude が SSE で吐いた分）と
    session jsonl 上に残った assistant message の整合性

呼び出し:
  driver.py --bwrap-args-file ... --hooks-log ... --outdir ...
            --strategy {strategy|all}
            --claude-projects-dir <path>  # session jsonl の置き場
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


BASELINE_PROMPT = (
    "Reply with exactly: 'ack-turn-1'. Nothing else."
)

# 2nd turn は十分長い応答を引き出して partial stream を観測しやすくする
SECOND_TURN_PROMPT = (
    "Please describe in 8 sentences (no fewer) what a Linux process group is, "
    "why setpgid() is used by shells, and what happens when SIGTERM is sent to "
    "a process group. Use simple words. End with the literal sentence: "
    "'POC_END_MARKER.'"
)

# resume プロセスへ投げる質問: 直前の user prompt が覚えられているか
RESUME_PROBE = (
    "What was my single most recent user message in this conversation? "
    "Reply with the first 12 words of it, then 'END.'. If you have no prior "
    "conversation context, reply exactly 'NO_PRIOR_CONTEXT.'"
)


class BwrappedClaude:
    """bwrap 内で claude を stream-json 双方向モードで起動するラッパ。"""

    def __init__(
        self,
        *,
        bwrap_args: list[str],
        session_id: str,
        outdir: Path,
        label: str,
        resume: bool = False,
    ):
        self.label = label
        self.outdir = outdir
        self.raw_out = outdir / f"{label}-raw-output.jsonl"
        self.raw_err = outdir / f"{label}-raw-stderr.log"
        self.session_id = session_id
        self.resume = resume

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
        if resume:
            claude_cmd += ["--resume", session_id]
        else:
            claude_cmd += ["--session-id", session_id]

        cmd = ["bwrap", *bwrap_args, "--", *claude_cmd]
        self.cmd = cmd
        sys.stderr.write(
            f"[{label}] spawn: {' '.join(shlex.quote(p) for p in cmd[:6])} ... "
            f"(--{'resume' if resume else 'session-id'} {session_id})\n"
        )
        sys.stderr.flush()

        self.start_ts = now_ms()
        self.proc = subprocess.Popen(
            cmd,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            bufsize=0,
            start_new_session=True,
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

    def send(self, text: str) -> int:
        """Send a user message and return the event-index marker for this turn.

        events[turn_marker:] は、この send 以降に到着した event のみを表す。
        wait_for_result_after / wait_for_first_stream_event_after はこの
        marker を使って per-turn に正しく待機する。
        """
        msg = {"type": "user", "message": {"role": "user", "content": text}}
        line = json.dumps(msg, ensure_ascii=False) + "\n"
        sys.stderr.write(f"[{self.label}/send] {text[:80]}...\n")
        turn_marker = len(self.events)
        assert self.proc.stdin is not None
        self.proc.stdin.write(line.encode("utf-8"))
        self.proc.stdin.flush()
        return turn_marker

    def wait_for_result_after(
        self, turn_marker: int, timeout_s: float = 180.0
    ) -> dict | None:
        deadline = time.time() + timeout_s
        while time.time() < deadline:
            for ev in self.events[turn_marker:]:
                if ev.get("type") == "result":
                    return ev
            time.sleep(0.05)
        return None

    def wait_for_first_stream_event_after(
        self, turn_marker: int, timeout_s: float = 60.0
    ) -> float | None:
        deadline = time.time() + timeout_s
        while time.time() < deadline:
            for ev in self.events[turn_marker:]:
                if ev.get("type") == "stream_event":
                    return ev.get("__recv_ts")
            time.sleep(0.01)
        return None

    def alive(self) -> bool:
        return self.proc.poll() is None

    def send_signal_to_group(self, sig: int) -> None:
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
        deadline = time.time() + timeout_s
        while time.time() < deadline:
            if not self.alive():
                return self.proc.returncode, now_ms()
            time.sleep(0.01)
        return None, now_ms()

    def collect_assistant_text(self, since: int = 0, prefer: str = "stream") -> str:
        """events[since:] から assistant text を返す。

        prefer="stream": stream_event の text_delta のみを連結
        prefer="final":  assistant 最終 message の text block のみを連結
        prefer="any":    上記をすべて連結 (重複しうる)

        partial detection には prefer="stream" を使うこと。"""
        chunks: list[str] = []
        for ev in self.events[since:]:
            if prefer in ("stream", "any") and ev.get("type") == "stream_event":
                ev_inner = ev.get("event", {})
                if ev_inner.get("type") == "content_block_delta":
                    delta = ev_inner.get("delta", {})
                    if delta.get("type") == "text_delta":
                        t = delta.get("text", "")
                        if t:
                            chunks.append(t)
            elif prefer in ("final", "any") and ev.get("type") == "assistant":
                msg = ev.get("message", {})
                for block in msg.get("content", []):
                    if isinstance(block, dict) and block.get("type") == "text":
                        t = block.get("text", "")
                        if t:
                            chunks.append(t)
        return "".join(chunks)


def snapshot_session_jsonl(claude_projects_dir: Path, session_id: str) -> dict:
    """~/.claude/projects/<encoded>/<sn>.jsonl の状態を snapshot。
    存在しない場合は exists=False で返す。"""
    p = claude_projects_dir / f"{session_id}.jsonl"
    if not p.exists():
        return {"path": str(p), "exists": False}
    raw = p.read_bytes()
    lines = raw.split(b"\n")
    nonempty = [ln for ln in lines if ln.strip()]
    last_line = nonempty[-1].decode("utf-8", errors="replace") if nonempty else ""
    # last line を parse 試行
    last_parsed: dict | None = None
    try:
        last_parsed = json.loads(last_line) if last_line else None
    except json.JSONDecodeError:
        last_parsed = None
    return {
        "path": str(p),
        "exists": True,
        "size_bytes": len(raw),
        "line_count": len(nonempty),
        "last_line_excerpt": last_line[:240],
        "last_line_type": (last_parsed or {}).get("type") if last_parsed else None,
    }


def detect_session_file(claude_projects_dir: Path, session_id: str) -> Path | None:
    p = claude_projects_dir / f"{session_id}.jsonl"
    return p if p.exists() else None


def run_strategy(
    *,
    strategy: str,
    bwrap_args: list[str],
    outdir: Path,
    claude_projects_dir: Path,
    sigterm_grace_s: float,
) -> dict:
    sys.stderr.write(f"\n=== strategy: {strategy} ===\n")
    sid = str(uuid.uuid4())
    sys.stderr.write(f"[{strategy}] session_id={sid}\n")

    snap_before_spawn = snapshot_session_jsonl(claude_projects_dir, sid)

    cp = BwrappedClaude(
        bwrap_args=bwrap_args, session_id=sid, outdir=outdir, label=strategy,
    )

    snap_after_spawn = None
    snap_after_baseline = None
    snap_after_kill = None

    baseline_ok = False
    partial_text_before_kill = ""
    first_2nd_stream: float | None = None

    kill_mode_summary = ""

    # ----- kill_before_any_turn は spawn 直後に kill -----
    if strategy == "kill_before_any_turn":
        # claude が起動して何か(system/init event)を吐くまで少し待つ
        deadline = time.time() + 5.0
        while time.time() < deadline and cp.first_event_ts is None:
            time.sleep(0.05)
        snap_after_spawn = snapshot_session_jsonl(claude_projects_dir, sid)
        t_term_sent = now_ms()
        cp.send_signal_to_group(signal.SIGKILL)
        kill_mode_summary = "SIGKILL before any user prompt"

    else:
        # baseline turn 1 で session を確実に成立させる
        marker_baseline = cp.send(BASELINE_PROMPT)
        baseline_result = cp.wait_for_result_after(marker_baseline, timeout_s=120.0)
        baseline_ok = bool(baseline_result and not baseline_result.get("is_error"))
        sys.stderr.write(
            f"[{strategy}] baseline turn ok={baseline_ok} "
            f"is_error={(baseline_result or {}).get('is_error')}\n"
        )
        snap_after_baseline = snapshot_session_jsonl(claude_projects_dir, sid)
        snap_after_spawn = snap_after_baseline  # 同じ意味

        if not baseline_ok:
            sys.stderr.write(f"[{strategy}] baseline failed, aborting strategy\n")
            cp.send_signal_to_group(signal.SIGKILL)
            cp.wait_exit(5.0)
            return {
                "strategy": strategy,
                "session_id": sid,
                "baseline_ok": False,
                "snapshots": {
                    "before_spawn": snap_before_spawn,
                    "after_baseline": snap_after_baseline,
                },
            }

        marker_2nd = cp.send(SECOND_TURN_PROMPT)

        if strategy == "sigkill_after_complete":
            res2 = cp.wait_for_result_after(marker_2nd, timeout_s=300.0)
            res2_ok = bool(res2 and not res2.get("is_error"))
            sys.stderr.write(
                f"[{strategy}] 2nd turn ok={res2_ok} is_error="
                f"{(res2 or {}).get('is_error')}\n"
            )
            partial_text_before_kill = cp.collect_assistant_text(
                since=marker_2nd, prefer="stream"
            )
            t_term_sent = now_ms()
            cp.send_signal_to_group(signal.SIGKILL)
            kill_mode_summary = "SIGKILL after 2nd turn fully completed"

        else:
            # 2nd turn の最初の stream_event を待つ
            first_2nd_stream = cp.wait_for_first_stream_event_after(
                marker_2nd, timeout_s=60.0
            )
            sys.stderr.write(
                f"[{strategy}] first stream_event of 2nd turn observed="
                f"{first_2nd_stream is not None}\n"
            )
            # 少し partial を貯める
            time.sleep(0.5)
            partial_text_before_kill = cp.collect_assistant_text(
                since=marker_2nd, prefer="stream"
            )
            sys.stderr.write(
                f"[{strategy}] partial assistant chars before kill={len(partial_text_before_kill)}\n"
            )

            t_term_sent = now_ms()
            if strategy == "sigkill_mid_partial":
                cp.send_signal_to_group(signal.SIGKILL)
                kill_mode_summary = "SIGKILL while assistant streaming"
            elif strategy == "sigterm_mid_partial":
                cp.send_signal_to_group(signal.SIGTERM)
                kill_mode_summary = (
                    f"SIGTERM while streaming, fallback SIGKILL after {sigterm_grace_s}s"
                )
            elif strategy == "stdin_close_mid_partial":
                cp.close_stdin()
                kill_mode_summary = "stdin EOF while assistant streaming"
            else:
                raise ValueError(f"unknown strategy: {strategy}")

    # ===== wait for exit =====
    if strategy in ("sigterm_mid_partial",):
        # SIGTERM grace
        deadline = time.time() + sigterm_grace_s
        while time.time() < deadline and cp.alive():
            time.sleep(0.05)
        if cp.alive():
            sys.stderr.write(f"[{strategy}] grace expired, sending SIGKILL\n")
            cp.send_signal_to_group(signal.SIGKILL)
    elif strategy == "stdin_close_mid_partial":
        # stdin EOF だけだと claude は応答を最後まで生成して exit する可能性
        # 長すぎる場合は SIGKILL fallback
        pass

    rc, t_proc_exit = cp.wait_exit(timeout_s=120.0)
    if rc is None:
        sys.stderr.write(f"[{strategy}] proc exit timeout, force SIGKILL\n")
        cp.send_signal_to_group(signal.SIGKILL)
        rc, t_proc_exit = cp.wait_exit(timeout_s=10.0)

    # session が flush され切るのを少し待つ
    time.sleep(1.0)
    snap_after_kill = snapshot_session_jsonl(claude_projects_dir, sid)

    # 改めて 2nd turn 以降の assistant text をかき集めて記録
    # (kill_before_any_turn では marker_2nd が無いので 0 から)
    final_partial_text = cp.collect_assistant_text(
        since=(marker_2nd if "marker_2nd" in locals() else 0),
        prefer="stream",
    )

    # ===== resume attempt =====
    resume_ok = False
    resume_response_text = ""
    resume_is_error: bool | None = None
    resume_remembered: bool | None = None

    # session file が無い場合は resume は意味がない
    sess_file = detect_session_file(claude_projects_dir, sid)
    if sess_file is None:
        sys.stderr.write(
            f"[{strategy}] no session file present after kill, skipping resume\n"
        )
    else:
        sys.stderr.write(f"[{strategy}] attempting --resume {sid}\n")
        try:
            cp2 = BwrappedClaude(
                bwrap_args=bwrap_args,
                session_id=sid,
                outdir=outdir,
                label=f"{strategy}-resume",
                resume=True,
            )
        except Exception as e:
            sys.stderr.write(f"[{strategy}] resume spawn failed: {e}\n")
            cp2 = None
        if cp2 is not None:
            marker_probe = cp2.send(RESUME_PROBE)
            res = cp2.wait_for_result_after(marker_probe, timeout_s=180.0)
            resume_text = cp2.collect_assistant_text(
                since=marker_probe, prefer="stream"
            ).strip()
            resume_response_text = resume_text[:600]
            resume_is_error = bool(res and res.get("is_error"))
            resume_ok = res is not None and not resume_is_error
            # 直前の prompt を覚えていそうか簡易判定
            # SECOND_TURN_PROMPT に含まれる特徴語と「NO_PRIOR_CONTEXT」を見る
            t_lower = resume_text.lower()
            if "no_prior_context" in t_lower:
                resume_remembered = False
            else:
                hits = sum(
                    1
                    for kw in ("linux", "process group", "setpgid", "sigterm")
                    if kw.lower() in t_lower
                )
                # 2nd turn を覚えていない場合、baseline 'ack-turn-1' を答える可能性
                if "ack-turn-1" in t_lower and hits == 0:
                    resume_remembered = "baseline_only"  # type: ignore[assignment]
                else:
                    resume_remembered = hits >= 1
            # cleanup
            cp2.send_signal_to_group(signal.SIGTERM)
            cp2.wait_exit(5.0)

    return {
        "strategy": strategy,
        "session_id": sid,
        "kill_mode": kill_mode_summary,
        "baseline_ok": baseline_ok if strategy != "kill_before_any_turn" else None,
        "snapshots": {
            "before_spawn": snap_before_spawn,
            "after_baseline_or_spawn": snap_after_spawn,
            "after_kill": snap_after_kill,
        },
        "timestamps_ms": {
            "spawn": cp.start_ts,
            "first_event": cp.first_event_ts,
            "first_stream_event_of_2nd_turn": first_2nd_stream,
            "term_sent": t_term_sent,
            "proc_exit": t_proc_exit,
        },
        "deltas_ms": {
            "term_to_proc_exit": (t_proc_exit - t_term_sent) if t_proc_exit else None,
        },
        "proc_exit_code": rc,
        "partial_text_chars_before_kill": len(partial_text_before_kill),
        "partial_text_chars_total": len(final_partial_text),
        "partial_text_tail": final_partial_text[-200:] if final_partial_text else "",
        "resume": {
            "attempted": sess_file is not None,
            "session_file_existed": sess_file is not None,
            "ok": resume_ok,
            "is_error": resume_is_error,
            "remembered_2nd_turn": resume_remembered,
            "response_excerpt": resume_response_text,
        },
    }


ALL_STRATEGIES = [
    "kill_before_any_turn",
    "sigkill_mid_partial",
    "sigterm_mid_partial",
    "stdin_close_mid_partial",
    "sigkill_after_complete",
]


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--bwrap-args-file", required=True)
    ap.add_argument("--worktree", required=True)
    ap.add_argument("--claude-projects-dir", required=True)
    ap.add_argument("--outdir", required=True)
    ap.add_argument(
        "--strategy",
        choices=ALL_STRATEGIES + ["all"],
        default="all",
    )
    ap.add_argument("--sigterm-grace-s", type=float, default=10.0)
    args = ap.parse_args()

    outdir = Path(args.outdir)
    outdir.mkdir(parents=True, exist_ok=True)
    claude_projects_dir = Path(args.claude_projects_dir)

    bwrap_args = [
        ln for ln in Path(args.bwrap_args_file).read_text().splitlines() if ln
    ]

    strategies = ALL_STRATEGIES if args.strategy == "all" else [args.strategy]

    results: dict = {"strategies": {}}
    for s in strategies:
        try:
            results["strategies"][s] = run_strategy(
                strategy=s,
                bwrap_args=bwrap_args,
                outdir=outdir,
                claude_projects_dir=claude_projects_dir,
                sigterm_grace_s=args.sigterm_grace_s,
            )
        except Exception as e:
            sys.stderr.write(f"[{s}] FATAL: {e!r}\n")
            results["strategies"][s] = {"error": repr(e)}

    summary_path = outdir / "summary.json"
    summary_path.write_text(json.dumps(results, indent=2, ensure_ascii=False))
    print("\n===== summary =====")
    print(json.dumps(results, indent=2, ensure_ascii=False))
    print(f"\nwrote: {summary_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
