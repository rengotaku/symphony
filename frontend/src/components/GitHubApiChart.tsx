import { useMemo } from "react";
import {
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import type { GitHubApiCallAggRow } from "@/schemas";
import { buildGitHubApiChartData } from "./GitHubApiChart.helpers";

interface GitHubApiChartProps {
  rows: GitHubApiCallAggRow[];
}

export function GitHubApiChart({ rows }: GitHubApiChartProps) {
  const data = useMemo(() => buildGitHubApiChartData(rows), [rows]);

  if (data.length === 0) {
    return (
      <div
        className="flex h-[360px] items-center justify-center rounded-md border border-dashed bg-card text-sm text-muted-foreground"
        role="status"
      >
        No data for the selected period.
      </div>
    );
  }

  return (
    <div className="h-[360px] w-full" data-testid="github-api-chart">
      <ResponsiveContainer width="100%" height="100%">
        <BarChart data={data} margin={{ top: 8, right: 16, bottom: 8, left: 8 }}>
          <CartesianGrid strokeDasharray="3 3" />
          <XAxis dataKey="label" />
          <YAxis allowDecimals={false} />
          <Tooltip formatter={(value: unknown) => [String(value), "Calls"]} />
          <Bar dataKey="count" fill="#f59e0b" name="API calls" />
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}
