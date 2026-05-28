import { describe, it, expect } from "vitest";
import { buildGitHubApiChartData, buildOpSummary } from "./GitHubApiChart.helpers";
import type { GitHubApiCallAggRow } from "@/schemas";

describe("buildGitHubApiChartData", () => {
  it("pivots rows into per-date datum with op keys", () => {
    const rows: GitHubApiCallAggRow[] = [
      { date: "2026-05-10", op: "pr view", count: 3, error_count: 0 },
      { date: "2026-05-10", op: "issue list", count: 1, error_count: 1 },
      { date: "2026-05-11", op: "pr view", count: 2, error_count: 0 },
    ];
    const { data, ops } = buildGitHubApiChartData(rows);

    expect(ops).toEqual(["issue list", "pr view"]);
    expect(data).toHaveLength(2);

    expect(data[0].label).toBe("2026-05-10");
    expect(data[0]["pr view"]).toBe(3);
    expect(data[0]["issue list"]).toBe(1);

    expect(data[1].label).toBe("2026-05-11");
    expect(data[1]["pr view"]).toBe(2);
  });

  it("returns empty data and ops for empty input", () => {
    const { data, ops } = buildGitHubApiChartData([]);
    expect(data).toEqual([]);
    expect(ops).toEqual([]);
  });

  it("aggregates counts when same date+op appears multiple times", () => {
    const rows: GitHubApiCallAggRow[] = [
      { date: "2026-05-10", op: "pr view", count: 2, error_count: 0 },
      { date: "2026-05-10", op: "pr view", count: 3, error_count: 1 },
    ];
    const { data } = buildGitHubApiChartData(rows);
    expect(data).toHaveLength(1);
    expect(data[0]["pr view"]).toBe(5);
  });
});

describe("buildOpSummary", () => {
  it("aggregates count and errorCount per op sorted by count desc", () => {
    const rows: GitHubApiCallAggRow[] = [
      { date: "2026-05-10", op: "pr view", count: 3, error_count: 0 },
      { date: "2026-05-11", op: "pr view", count: 2, error_count: 1 },
      { date: "2026-05-10", op: "issue list", count: 1, error_count: 0 },
    ];
    const summary = buildOpSummary(rows);
    expect(summary).toHaveLength(2);
    expect(summary[0].op).toBe("pr view");
    expect(summary[0].count).toBe(5);
    expect(summary[0].errorCount).toBe(1);
    expect(summary[1].op).toBe("issue list");
    expect(summary[1].count).toBe(1);
  });

  it("returns empty array for empty input", () => {
    expect(buildOpSummary([])).toEqual([]);
  });
});
