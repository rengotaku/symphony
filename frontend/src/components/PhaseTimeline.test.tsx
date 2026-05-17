import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { PhaseTimeline } from "./PhaseTimeline";
import type { PhaseSegment } from "@/hooks/useRunLogStream";

describe("PhaseTimeline", () => {
  it("renders empty state when segments is empty", () => {
    render(<PhaseTimeline segments={[]} />);
    expect(screen.getByTestId("phase-timeline-empty")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      "Phase 遷移は記録されていません"
    );
  });

  it("renders a bar segment for each phase segment", () => {
    const segments: PhaseSegment[] = [
      {
        phase: "idle",
        startedAt: "2026-05-13T07:00:00Z",
        endedAt: "2026-05-13T07:00:10Z",
        durationSec: 10,
      },
      {
        phase: "thinking",
        startedAt: "2026-05-13T07:00:10Z",
        endedAt: "2026-05-13T07:00:55Z",
        durationSec: 45,
      },
      { phase: "writing", startedAt: "2026-05-13T07:00:55Z", durationSec: 0 },
    ];
    render(<PhaseTimeline segments={segments} />);
    expect(screen.getByTestId("phase-timeline")).toBeInTheDocument();
    const bars = screen.getAllByTestId("phase-segment");
    expect(bars).toHaveLength(3);
    expect(bars[0]).toHaveAttribute("data-phase", "idle");
    expect(bars[1]).toHaveAttribute("data-phase", "thinking");
    expect(bars[2]).toHaveAttribute("data-phase", "writing");
  });

  it("shows duration in title attribute for each segment", () => {
    const segments: PhaseSegment[] = [
      {
        phase: "idle",
        startedAt: "2026-05-13T07:00:00Z",
        endedAt: "2026-05-13T07:00:12Z",
        durationSec: 12,
      },
      { phase: "thinking", startedAt: "2026-05-13T07:00:12Z", durationSec: 0 },
    ];
    render(<PhaseTimeline segments={segments} />);
    const bars = screen.getAllByTestId("phase-segment");
    expect(bars[0]).toHaveAttribute("title", "idle (12s)");
    expect(bars[1]).toHaveAttribute("title", "thinking (0s 進行中)");
  });

  it("renders a single segment at 100% (no transition)", () => {
    const segments: PhaseSegment[] = [
      { phase: "idle", startedAt: "2026-05-13T07:00:00Z", durationSec: 5 },
    ];
    render(<PhaseTimeline segments={segments} />);
    const bars = screen.getAllByTestId("phase-segment");
    expect(bars).toHaveLength(1);
  });

  it("renders unknown phase without crashing", () => {
    const segments: PhaseSegment[] = [
      {
        phase: "unknown_future_phase",
        startedAt: "2026-05-13T07:00:00Z",
        durationSec: 10,
      },
    ];
    render(<PhaseTimeline segments={segments} />);
    const bar = screen.getByTestId("phase-segment");
    expect(bar).toHaveAttribute("data-phase", "unknown_future_phase");
  });

  it("shows phase labels in the text list", () => {
    const segments: PhaseSegment[] = [
      {
        phase: "idle",
        startedAt: "2026-05-13T07:00:00Z",
        endedAt: "2026-05-13T07:00:10Z",
        durationSec: 10,
      },
      { phase: "thinking", startedAt: "2026-05-13T07:00:10Z", durationSec: 45 },
    ];
    render(<PhaseTimeline segments={segments} />);
    const labels = screen.getAllByTestId("phase-label");
    expect(labels).toHaveLength(2);
    expect(labels[0]).toHaveTextContent("idle");
    expect(labels[1]).toHaveTextContent("thinking");
  });

  it("shows (進行中) for the last segment without endedAt", () => {
    const segments: PhaseSegment[] = [
      { phase: "writing", startedAt: "2026-05-13T07:00:00Z", durationSec: 30 },
    ];
    render(<PhaseTimeline segments={segments} />);
    expect(screen.getByText("(進行中)")).toBeInTheDocument();
  });

  it("formats duration as minutes and seconds for long phases", () => {
    const segments: PhaseSegment[] = [
      {
        phase: "thinking",
        startedAt: "2026-05-13T07:00:00Z",
        endedAt: "2026-05-13T07:03:12Z",
        durationSec: 192,
      },
    ];
    render(<PhaseTimeline segments={segments} />);
    expect(screen.getByTestId("phase-segment")).toHaveAttribute(
      "title",
      "thinking (3m12s)"
    );
  });
});
