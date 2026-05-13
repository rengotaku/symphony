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
