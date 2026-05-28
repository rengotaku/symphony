import type { GitHubApiCallAggRow } from "@/schemas";

export type GitHubApiChartDatum = Record<string, string | number>;

export function buildGitHubApiChartData(rows: GitHubApiCallAggRow[]): {
  data: GitHubApiChartDatum[];
  ops: string[];
} {
  const opsSet = new Set<string>();
  const byDate = new Map<string, GitHubApiChartDatum>();

  for (const row of rows) {
    opsSet.add(row.op);
    if (!byDate.has(row.date)) {
      byDate.set(row.date, { label: row.date });
    }
    const datum = byDate.get(row.date)!;
    datum[row.op] = ((datum[row.op] as number) || 0) + row.count;
  }

  const ops = [...opsSet].sort();
  const data = [...byDate.values()].sort((a, b) =>
    String(a.label).localeCompare(String(b.label))
  );

  return { data, ops };
}

export interface OpSummary {
  op: string;
  count: number;
  errorCount: number;
}

export function buildOpSummary(rows: GitHubApiCallAggRow[]): OpSummary[] {
  const map = new Map<string, OpSummary>();
  for (const row of rows) {
    const existing = map.get(row.op);
    if (existing) {
      existing.count += row.count;
      existing.errorCount += row.error_count;
    } else {
      map.set(row.op, { op: row.op, count: row.count, errorCount: row.error_count });
    }
  }
  return [...map.values()].sort((a, b) => b.count - a.count);
}
