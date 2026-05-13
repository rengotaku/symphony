import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { EventTimeline } from "./EventTimeline";
import type { ParsedLogEvent } from "@/schemas";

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

  it("renders one row per event with the kind tag", () => {
    render(<EventTimeline events={events} />);
    expect(screen.getByTestId("event-timeline")).toBeInTheDocument();
    expect(screen.getByText("phase=writing tools=12")).toBeInTheDocument();
    expect(screen.getByText("tool_use: Read")).toBeInTheDocument();
    expect(screen.getAllByText(/heartbeat|assistant/i).length).toBeGreaterThanOrEqual(2);
  });
});
