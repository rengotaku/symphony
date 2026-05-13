import { useMemo } from "react";
import {
  Bar,
  BarChart,
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import { formatTokens } from "@/lib/format";
import type { AggRow, AggregateGroupBy } from "@/schemas";
import type { ChartType } from "./ChartTypeToggle";
import { buildChartData } from "./TokenChart.helpers";

const SERIES = [
  { key: "input", label: "Input", color: "#2563eb" },
  { key: "output", label: "Output", color: "#16a34a" },
  { key: "cache", label: "Cache", color: "#a855f7" },
] as const;

type SeriesKey = (typeof SERIES)[number]["key"];

interface TokenChartProps {
  rows: AggRow[];
  groupBy: AggregateGroupBy;
  chartType: ChartType;
}

export function TokenChart({ rows, groupBy, chartType }: TokenChartProps) {
  const data = useMemo(() => buildChartData(rows, groupBy), [rows, groupBy]);
  const tickFormatter = (v: number) => compactNumber(v);

  if (data.length === 0) {
    return <EmptyState />;
  }

  return (
    <div className="h-[360px] w-full" data-testid="token-chart">
      <ResponsiveContainer width="100%" height="100%">
        {chartType === "stacked-bar" ? (
          <BarChart data={data} margin={{ top: 8, right: 16, bottom: 8, left: 8 }}>
            <CartesianGrid strokeDasharray="3 3" />
            <XAxis dataKey="label" />
            <YAxis tickFormatter={tickFormatter} />
            <Tooltip formatter={tooltipFormatter} />
            <Legend />
            {SERIES.map((s) => (
              <Bar
                key={s.key}
                dataKey={s.key}
                stackId="tokens"
                fill={s.color}
                name={s.label}
              />
            ))}
          </BarChart>
        ) : (
          <LineChart data={data} margin={{ top: 8, right: 16, bottom: 8, left: 8 }}>
            <CartesianGrid strokeDasharray="3 3" />
            <XAxis dataKey="label" />
            <YAxis tickFormatter={tickFormatter} />
            <Tooltip formatter={tooltipFormatter} />
            <Legend />
            {SERIES.map((s) => (
              <Line
                key={s.key}
                type="monotone"
                dataKey={s.key}
                stroke={s.color}
                strokeWidth={2}
                dot={false}
                name={s.label}
              />
            ))}
          </LineChart>
        )}
      </ResponsiveContainer>
    </div>
  );
}

function tooltipFormatter(value: unknown, name: unknown): [string, string] {
  const num = typeof value === "number" ? value : Number(value ?? 0);
  return [formatTokens(num), seriesLabel(String(name) as SeriesKey)];
}

function compactNumber(value: number): string {
  if (Math.abs(value) >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (Math.abs(value) >= 1_000) return `${(value / 1_000).toFixed(1)}k`;
  return String(value);
}

function seriesLabel(key: SeriesKey): string {
  const s = SERIES.find((x) => x.key === key);
  return s?.label ?? key;
}

function EmptyState() {
  return (
    <div
      className="flex h-[360px] items-center justify-center rounded-md border border-dashed bg-card text-sm text-muted-foreground"
      role="status"
    >
      No data for the selected period.
    </div>
  );
}
