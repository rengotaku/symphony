import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { TokenChartSplit } from "./TokenChartSplit";
import type { AggRow } from "@/schemas";

function row(partial: Partial<AggRow>): AggRow {
  return {
    key: "k",
    runs: 0,
    input_tokens: 0,
    output_tokens: 0,
    cache_read: 0,
    cache_write: 0,
    ...partial,
  };
}

describe("TokenChartSplit", () => {
  it("renders the empty state when rows is empty", () => {
    render(<TokenChartSplit rows={[]} groupBy="model" />);
    expect(screen.getByText(/No data for the selected period/i)).toBeInTheDocument();
  });

  it("renders a card for each row", () => {
    const rows = [
      row({ key: "claude-sonnet-4-6", input_tokens: 1000 }),
      row({ key: "claude-opus-4-7", input_tokens: 500 }),
    ];
    render(<TokenChartSplit rows={rows} groupBy="model" />);
    expect(screen.getAllByTestId("split-chart-card")).toHaveLength(2);
  });

  it("displays each model name as the card title", () => {
    const rows = [
      row({ key: "claude-sonnet-4-6", input_tokens: 1000 }),
      row({ key: "claude-opus-4-7", input_tokens: 500 }),
    ];
    render(<TokenChartSplit rows={rows} groupBy="model" />);
    expect(screen.getByText("claude-sonnet-4-6")).toBeInTheDocument();
    expect(screen.getByText("claude-opus-4-7")).toBeInTheDocument();
  });

  it("renders all rows without truncating to top 10", () => {
    const rows = Array.from({ length: 15 }, (_, i) =>
      row({ key: `model-${i}`, input_tokens: i + 1 })
    );
    render(<TokenChartSplit rows={rows} groupBy="model" />);
    expect(screen.getAllByTestId("split-chart-card")).toHaveLength(15);
  });

  it("renders with repo groupBy without crashing", () => {
    const rows = [row({ key: "rengotaku/symphony", input_tokens: 5000 })];
    render(<TokenChartSplit rows={rows} groupBy="repo" />);
    expect(screen.getByText("rengotaku/symphony")).toBeInTheDocument();
  });

  it("wraps all cards in the split container", () => {
    const rows = [row({ key: "m1", input_tokens: 100 })];
    render(<TokenChartSplit rows={rows} groupBy="model" />);
    expect(screen.getByTestId("token-chart-split")).toBeInTheDocument();
  });
});
