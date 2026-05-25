import { describe, it, expect } from "vitest";
import { buildGitHubApiChartData } from "./GitHubApiChart.helpers";
import type { GitHubApiCallAggRow } from "@/schemas";

describe("buildGitHubApiChartData", () => {
  it("maps rows to label/count pairs", () => {
    const rows: GitHubApiCallAggRow[] = [
      { date: "2026-05-10", count: 3 },
      { date: "2026-05-11", count: 7 },
    ];
    const data = buildGitHubApiChartData(rows);
    expect(data).toEqual([
      { label: "2026-05-10", count: 3 },
      { label: "2026-05-11", count: 7 },
    ]);
  });

  it("returns empty array for empty input", () => {
    expect(buildGitHubApiChartData([])).toEqual([]);
  });
});
