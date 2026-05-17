import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen } from "@testing-library/react";

import { EventTimeline } from "./EventTimeline";
import type { ParsedLogEvent } from "@/schemas";

function makeEvents(count: number): ParsedLogEvent[] {
  return Array.from({ length: count }, (_, i) => ({
    id: String(i + 1),
    raw: "{}",
    kind: "assistant",
    ts: "2026-05-13T07:29:00Z",
    summary: `event ${i + 1}`,
  }));
}

const events: ParsedLogEvent[] = [
  {
    id: "1",
    raw: "{}",
    kind: "heartbeat",
    ts: "2026-05-13T07:29:00Z",
    summary: "phase=writing tools=12",
  },
  {
    id: "2",
    raw: "{}",
    kind: "assistant",
    summary: "tool_use: Read",
  },
];

describe("EventTimeline", () => {
  it("renders an empty placeholder when no events", () => {
    render(<EventTimeline events={[]} />);
    expect(screen.getByRole("status")).toHaveTextContent("イベント未受信");
  });

  it("renders one row per event with the kind tag (< 20 events, no virtual scroll)", () => {
    render(<EventTimeline events={events} />);
    expect(screen.getByTestId("event-timeline")).toBeInTheDocument();
    expect(screen.getByText("phase=writing tools=12")).toBeInTheDocument();
    expect(screen.getByText("tool_use: Read")).toBeInTheDocument();
    expect(screen.getAllByText(/heartbeat|assistant/i).length).toBeGreaterThanOrEqual(2);
  });

  it("uses regular rendering when events < 20", () => {
    render(<EventTimeline events={makeEvents(19)} />);
    expect(screen.getByTestId("event-timeline")).toBeInTheDocument();
    expect(screen.queryByTestId("event-timeline-virtual")).not.toBeInTheDocument();
  });

  it("uses virtual scroll when events >= 20", () => {
    render(<EventTimeline events={makeEvents(20)} />);
    expect(screen.getByTestId("event-timeline-virtual")).toBeInTheDocument();
    expect(screen.queryByTestId("event-timeline")).not.toBeInTheDocument();
  });

  describe("virtual scroll with 1000 events", () => {
    beforeEach(() => {
      vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({
        height: 448,
        width: 800,
        top: 0,
        left: 0,
        right: 800,
        bottom: 448,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
    });

    afterEach(() => {
      vi.restoreAllMocks();
    });

    it("renders fewer DOM rows than the total 1000 events", () => {
      const largeEvents = makeEvents(1000);
      render(<EventTimeline events={largeEvents} />);
      const container = screen.getByTestId("event-timeline-virtual");
      expect(container).toBeInTheDocument();
      // With height=448 and row height=32, at most ~14 + overscan(8) = ~22 rows should render
      const rows = container.querySelectorAll("[data-kind]");
      expect(rows.length).toBeLessThan(1000);
    });
  });
});
