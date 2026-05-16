import { describe, it, expect } from "vitest";

import { parseLogLine } from "./runs";

describe("parseLogLine", () => {
  it("returns null for blank input", () => {
    expect(parseLogLine("")).toBeNull();
    expect(parseLogLine("   \n")).toBeNull();
  });

  it("classifies heartbeat events", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-13T07:29:00Z",
        kind: "heartbeat",
        elapsed_min: 5,
        tools: 12,
        last_tool: "Bash",
        api: 4,
        phase: "writing",
      })
    );
    expect(ev?.kind).toBe("heartbeat");
    expect(ev?.ts).toBe("2026-05-13T07:29:00Z");
    expect(ev?.summary).toContain("phase=writing");
    expect(ev?.summary).toContain("tools=12");
    expect(ev?.summary).toContain("last=Bash");
  });

  it("classifies assistant tool_use events", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "assistant",
        message: {
          content: [{ type: "tool_use", name: "Read", input: {} }],
        },
      })
    );
    expect(ev?.kind).toBe("assistant");
    expect(ev?.summary).toBe("tool_use: Read");
  });

  it("classifies assistant text events", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "assistant",
        message: { content: [{ type: "text", text: "hello world" }] },
      })
    );
    expect(ev?.kind).toBe("assistant");
    expect(ev?.summary).toBe("hello world");
  });

  it("classifies result events with is_error", () => {
    const ok = parseLogLine(JSON.stringify({ type: "result", is_error: false }));
    expect(ok?.kind).toBe("result");
    expect(ok?.summary).toBe("result (ok)");

    const err = parseLogLine(JSON.stringify({ type: "result", is_error: true }));
    expect(err?.summary).toBe("result (error)");
  });

  it("falls back to text kind for non-JSON lines", () => {
    const ev = parseLogLine("[pattern] explore detected");
    expect(ev?.kind).toBe("text");
    expect(ev?.summary).toBe("[pattern] explore detected");
  });

  it("truncates long text content", () => {
    const ev = parseLogLine("x".repeat(500));
    expect(ev?.summary.length).toBeLessThanOrEqual(201);
    expect(ev?.summary.endsWith("…")).toBe(true);
  });
});

describe("stream_event summarization", () => {
  it("extracts text_delta from content_block_delta", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "stream_event",
        event: {
          type: "content_block_delta",
          delta: { type: "text_delta", text: "hello world" },
        },
      })
    );
    expect(ev?.kind).toBe("stream_event");
    expect(ev?.summary).toContain("text_delta");
    expect(ev?.summary).toContain("hello world");
  });

  it("extracts input_json_delta from content_block_delta", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "stream_event",
        event: {
          type: "content_block_delta",
          delta: { type: "input_json_delta", partial_json: '{"key":' },
        },
      })
    );
    expect(ev?.summary).toContain("tool_input_delta");
    expect(ev?.summary).toContain('{"key":');
  });

  it("extracts thinking_delta from content_block_delta", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "stream_event",
        event: {
          type: "content_block_delta",
          delta: { type: "thinking_delta", thinking: "I am thinking" },
        },
      })
    );
    expect(ev?.summary).toContain("thinking_delta");
    expect(ev?.summary).toContain("I am thinking");
  });

  it("shows message_stop for message_stop event", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "stream_event",
        event: { type: "message_stop" },
      })
    );
    expect(ev?.summary).toContain("message_stop");
  });
});

describe("tool_use input in summary", () => {
  it("includes file_path in Read tool_use summary", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "assistant",
        message: {
          content: [
            {
              type: "tool_use",
              name: "Read",
              input: { file_path: "/path/to/file.ts", limit: 100 },
            },
          ],
        },
      })
    );
    expect(ev?.summary).toContain("tool_use: Read");
    expect(ev?.summary).toContain("/path/to/file.ts");
  });

  it("includes command in Bash tool_use summary", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "assistant",
        message: {
          content: [
            {
              type: "tool_use",
              name: "Bash",
              input: { command: "ls -la /tmp" },
            },
          ],
        },
      })
    );
    expect(ev?.summary).toContain("tool_use: Bash");
    expect(ev?.summary).toContain("ls -la /tmp");
  });

  it("includes JSON input for generic tools", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "assistant",
        message: {
          content: [
            {
              type: "tool_use",
              name: "Glob",
              input: { pattern: "**/*.ts" },
            },
          ],
        },
      })
    );
    expect(ev?.summary).toContain("tool_use: Glob");
    expect(ev?.summary).toContain("**/*.ts");
  });
});

describe("tool_result content in summary", () => {
  it("includes text content in tool_result summary", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "user",
        message: {
          content: [
            {
              type: "tool_result",
              content: [{ type: "text", text: "File contents here" }],
            },
          ],
        },
      })
    );
    expect(ev?.summary).toContain("tool_result");
    expect(ev?.summary).toContain("File contents here");
  });

  it("includes string content in tool_result summary", () => {
    const ev = parseLogLine(
      JSON.stringify({
        type: "user",
        message: {
          content: [
            {
              type: "tool_result",
              content: "direct string result",
            },
          ],
        },
      })
    );
    expect(ev?.summary).toContain("tool_result");
    expect(ev?.summary).toContain("direct string result");
  });
});

describe("unknown type forward compatibility", () => {
  it("uses the type string for unknown events instead of 'unknown'", () => {
    const ev = parseLogLine(
      JSON.stringify({ type: "new_future_event_type", data: "something" })
    );
    expect(ev?.kind).toBe("new_future_event_type");
    expect(ev?.kind).not.toBe("unknown");
  });
});

describe("hook events", () => {
  it("classifies InstructionsLoaded hook events as 'hook' kind", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-16T11:58:03.949Z",
        hook: "InstructionsLoaded",
        data: {
          session_id: "abc123",
          file_path: "/path/to/instructions.md",
          memory_type: "User",
          hook_event_name: "InstructionsLoaded",
          load_reason: "session_start",
        },
      })
    );
    expect(ev?.kind).toBe("hook");
    expect(ev?.ts).toBe("2026-05-16T11:58:03.949Z");
    expect(ev?.summary).toContain("instructions.md");
    expect(ev?.summary).toContain("User");
  });

  it("summarizes PreToolUse hook events with tool_name", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-16T11:58:04Z",
        hook: "PreToolUse",
        data: { tool_name: "Read" },
      })
    );
    expect(ev?.kind).toBe("hook");
    expect(ev?.summary).toContain("pre_tool: Read");
  });

  it("summarizes PostToolUse hook events with tool_name", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-16T11:58:05Z",
        hook: "PostToolUse",
        data: { tool_name: "Bash" },
      })
    );
    expect(ev?.kind).toBe("hook");
    expect(ev?.summary).toContain("post_tool: Bash");
  });

  it("summarizes Stop hook events with stop_reason", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-16T11:58:06Z",
        hook: "Stop",
        data: { stop_reason: "end_turn" },
      })
    );
    expect(ev?.kind).toBe("hook");
    expect(ev?.summary).toContain("stop");
    expect(ev?.summary).toContain("end_turn");
  });

  it("summarizes unknown hook names with the hook name in summary", () => {
    const ev = parseLogLine(
      JSON.stringify({
        ts: "2026-05-16T11:58:07Z",
        hook: "NewFutureHook",
        data: { hook_event_name: "NewFutureHook" },
      })
    );
    expect(ev?.kind).toBe("hook");
    expect(ev?.summary).not.toBe("unknown");
    expect(ev?.summary).toContain("NewFutureHook");
  });

  it("does not return 'unknown' for any hook event", () => {
    const hooks = [
      "InstructionsLoaded",
      "PreToolUse",
      "PostToolUse",
      "Stop",
      "PreCompact",
      "Notification",
      "SessionStart",
    ];
    for (const hook of hooks) {
      const ev = parseLogLine(
        JSON.stringify({ ts: "2026-05-16T12:00:00Z", hook, data: {} })
      );
      expect(ev?.kind).toBe("hook");
      expect(ev?.summary).not.toBe("unknown");
    }
  });
});

describe("SSE envelope with received_at", () => {
  it("extracts ts from received_at when event has no ts", () => {
    const envelope = JSON.stringify({
      received_at: "2026-05-16T10:00:00Z",
      line: JSON.stringify({ type: "assistant", message: { content: [] } }),
    });
    const ev = parseLogLine(envelope);
    expect(ev?.ts).toBe("2026-05-16T10:00:00Z");
    expect(ev?.kind).toBe("assistant");
  });

  it("prefers event's own ts over received_at for heartbeats", () => {
    const envelope = JSON.stringify({
      received_at: "2026-05-16T10:00:00Z",
      line: JSON.stringify({
        ts: "2026-05-13T07:29:00Z",
        kind: "heartbeat",
        elapsed_min: 5,
        tools: 12,
        api: 4,
        phase: "writing",
      }),
    });
    const ev = parseLogLine(envelope);
    expect(ev?.ts).toBe("2026-05-13T07:29:00Z");
    expect(ev?.kind).toBe("heartbeat");
  });

  it("sets raw to inner line content not envelope", () => {
    const innerLine = JSON.stringify({ type: "assistant", message: { content: [] } });
    const envelope = JSON.stringify({
      received_at: "2026-05-16T10:00:00Z",
      line: innerLine,
    });
    const ev = parseLogLine(envelope);
    expect(ev?.raw).toBe(innerLine);
  });
});
