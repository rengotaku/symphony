import type { GitHubApiCallAggRow } from "@/schemas";

export interface GitHubApiChartDatum {
  label: string;
  count: number;
}

export function buildGitHubApiChartData(
  rows: GitHubApiCallAggRow[]
): GitHubApiChartDatum[] {
  return rows.map((r) => ({ label: r.date, count: r.count }));
}
