import { useMemo } from "react";
import {
  Bar,
  BarChart,
  CartesianGrid,
  Legend,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import type { GitHubApiCallAggRow } from "@/schemas";
import { buildGitHubApiChartData, buildOpSummary } from "./GitHubApiChart.helpers";

const OP_COLORS = [
  "#f59e0b",
  "#3b82f6",
  "#22c55e",
  "#ef4444",
  "#8b5cf6",
  "#ec4899",
  "#06b6d4",
  "#f97316",
];

interface GitHubApiChartProps {
  rows: GitHubApiCallAggRow[];
}

export function GitHubApiChart({ rows }: GitHubApiChartProps) {
  const { data, ops } = useMemo(() => buildGitHubApiChartData(rows), [rows]);
  const opSummary = useMemo(() => buildOpSummary(rows), [rows]);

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
    <div className="space-y-4">
      <div className="h-[360px] w-full" data-testid="github-api-chart">
        <ResponsiveContainer width="100%" height="100%">
          <BarChart data={data} margin={{ top: 8, right: 16, bottom: 8, left: 8 }}>
            <CartesianGrid strokeDasharray="3 3" />
            <XAxis dataKey="label" />
            <YAxis allowDecimals={false} />
            <Tooltip />
            <Legend />
            {ops.map((op, i) => (
              <Bar
                key={op}
                dataKey={op}
                stackId="a"
                fill={OP_COLORS[i % OP_COLORS.length]}
                name={op}
              />
            ))}
          </BarChart>
        </ResponsiveContainer>
      </div>

      {opSummary.length > 0 && (
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b text-left text-muted-foreground">
                <th className="pb-1 pr-4 font-normal">Subcommand</th>
                <th className="pb-1 pr-4 text-right font-normal">件数</th>
                <th className="pb-1 text-right font-normal">エラー</th>
              </tr>
            </thead>
            <tbody>
              {opSummary.map((s) => (
                <tr key={s.op}>
                  <td className="py-0.5 pr-4 font-mono">{s.op}</td>
                  <td className="py-0.5 pr-4 text-right">{s.count.toLocaleString()}</td>
                  <td
                    className={`py-0.5 text-right ${s.errorCount > 0 ? "font-semibold text-destructive" : "text-muted-foreground"}`}
                  >
                    {s.errorCount > 0 ? s.errorCount.toLocaleString() : "—"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
