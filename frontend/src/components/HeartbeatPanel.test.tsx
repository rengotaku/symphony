import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";

import { HeartbeatPanel } from "./HeartbeatPanel";

const HB = {
  ts: "2026-05-13T07:29:00Z",
  elapsed_min: 5,
  modified: 2,
  tools: 12,
  last_tool: "Bash",
  api: 4,
  phase: "writing",
  ci_grace: "",
  compact_grace: "",
};

describe("HeartbeatPanel", () => {
  it("shows tools / api / phase from heartbeat data", () => {
    render(<HeartbeatPanel heartbeat={HB} />);
    expect(screen.getByTestId("heartbeat-panel")).toBeInTheDocument();
    expect(screen.getByText("12")).toBeInTheDocument();
    expect(screen.getByText("4")).toBeInTheDocument();
    expect(screen.getByTestId("phase-badge")).toHaveTextContent("writing");
    expect(screen.getByText(/last: Bash/i)).toBeInTheDocument();
  });

  it("renders loading state when no data yet", () => {
    render(<HeartbeatPanel heartbeat={undefined} loading />);
    expect(screen.getByRole("status")).toHaveTextContent("Heartbeat 取得中");
  });

  it("renders error state when errorMessage is set", () => {
    render(<HeartbeatPanel heartbeat={undefined} errorMessage="boom" />);
    expect(screen.getByRole("status")).toHaveTextContent("boom");
  });

  it("renders no-data state when no heartbeat and not loading", () => {
    render(<HeartbeatPanel heartbeat={undefined} />);
    expect(screen.getByRole("status")).toHaveTextContent("Heartbeat 未記録");
  });
});
