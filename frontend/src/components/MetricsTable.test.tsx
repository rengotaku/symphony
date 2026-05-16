import { describe, it, expect } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { render, screen } from "@testing-library/react";
import { MetricsTable } from "./MetricsTable";
import type { MetricRow } from "@/schemas";

const baseRow: MetricRow = {
  item_id: "PVTI_1",
  issue_url: "https://github.com/rengotaku/symphony/issues/9",
  repo: "rengotaku/symphony",
  issue_kind: "feature",
  model: "claude-sonnet-4-6",
  input_tokens: 1000,
  output_tokens: 200,
  cache_read: 0,
  cache_write: 100,
  duration_sec: 60,
  exit_code: 0,
  status: "In review",
  started_at: "2026-05-12T10:00:00Z",
  finished_at: "2026-05-12T10:01:00Z",
  worktree_path: "/home/u/Workspace/symphony/symphony--feat-issue-9-abc123",
};

function renderTable(
  rows: MetricRow[],
  activeRunMap?: Map<string, string>
) {
  return render(
    <MemoryRouter>
      <MetricsTable rows={rows} activeRunMap={activeRunMap} />
    </MemoryRouter>
  );
}

describe("MetricsTable", () => {
  it("renders Worktree column header", () => {
    renderTable([baseRow]);
    expect(screen.getByRole("columnheader", { name: "Worktree" })).toBeInTheDocument();
  });

  it("shows last path segment in Worktree cell with full path as title", () => {
    renderTable([baseRow]);
    const cell = screen.getByTitle(baseRow.worktree_path);
    expect(cell).toHaveTextContent("symphony--feat-issue-9-abc123");
  });

  it("shows '—' in Worktree cell when worktree_path is empty", () => {
    renderTable([{ ...baseRow, worktree_path: "" }]);
    const cells = screen.getAllByRole("cell");
    const worktreeCell = cells.find((c) => c.textContent === "—");
    expect(worktreeCell).toBeDefined();
  });

  it("applies live highlight class when item_id is in activeRunMap", () => {
    const activeRunMap = new Map([["PVTI_1", "PVTI_1-1778000000"]]);
    const { container } = renderTable([baseRow], activeRunMap);
    const liveRow = container.querySelector("tr.bg-amber-500\\/10");
    expect(liveRow).not.toBeNull();
  });

  it("does not apply live highlight when item_id is not in activeRunMap", () => {
    const activeRunMap = new Map([["OTHER_ID", "OTHER-1778000000"]]);
    const { container } = renderTable([baseRow], activeRunMap);
    const liveRow = container.querySelector("tr.bg-amber-500\\/10");
    expect(liveRow).toBeNull();
  });

  it("shows Live badge linking to /runs/live/:runId when live", () => {
    const activeRunMap = new Map([["PVTI_1", "PVTI_1-1778000000"]]);
    renderTable([baseRow], activeRunMap);
    const badge = screen.getByRole("link", { name: /Live →/i });
    expect(badge).toHaveAttribute("href", "/runs/live/PVTI_1-1778000000");
  });

  it("does not show Live badge when row is not live", () => {
    renderTable([baseRow]);
    expect(screen.queryByRole("link", { name: /Live →/i })).not.toBeInTheDocument();
  });

  it("does not show Live badge when activeRunMap is not provided", () => {
    renderTable([baseRow]);
    expect(screen.queryByRole("link", { name: /Live →/i })).not.toBeInTheDocument();
  });
});
