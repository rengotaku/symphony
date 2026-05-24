import { useMemo } from "react";
import {
  Bar,
  CartesianGrid,
  ComposedChart,
  Legend,
  Line,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import { formatTokens } from "@/lib/format";
import type { AggRow, AggregateGroupBy } from "@/schemas";
import { buildChartData, type ChartDatum } from "./TokenChart.helpers";

const BAR_SERIES = [{ key: "cache", label: "Cache", color: "#a855f7" }] as const;

const LINE_SERIES = [
  { key: "input", label: "Input", color: "#2563eb" },
  { key: "output", label: "Output", color: "#16a34a" },
] as const;

type SeriesKey = "cache" | "input" | "output";

interface TokenChartProps {
  rows: AggRow[];
  groupBy: AggregateGroupBy;
}

export function TokenChart({ rows, groupBy }: TokenChartProps) {
  const data = useMemo(() => buildChartData(rows, groupBy), [rows, groupBy]);
  const tickFormatter = (v: number) => compactNumber(v);

  if (data.length === 0) {
    return <EmptyState />;
  }

  return (
    <div className="h-[360px] w-full" data-testid="token-chart">
      <ResponsiveContainer width="100%" height="100%">
        <ComposedChart data={data} margin={{ top: 8, right: 16, bottom: 8, left: 8 }}>
          <CartesianGrid strokeDasharray="3 3" />
          <XAxis dataKey="label" />
          <YAxis yAxisId="left" tickFormatter={tickFormatter} />
          <YAxis yAxisId="right" orientation="right" tickFormatter={tickFormatter} />
          <Tooltip formatter={tooltipFormatter} />
          <Legend />
          {BAR_SERIES.map((s) => (
            <Bar
              key={s.key}
              yAxisId="left"
              dataKey={s.key}
              fill={s.color}
              name={s.label}
            />
          ))}
          {LINE_SERIES.map((s) => (
            <Line
              key={s.key}
              yAxisId="right"
              type="monotone"
              dataKey={s.key}
              stroke={s.color}
              strokeWidth={2}
              dot={false}
              name={s.label}
            />
          ))}
        </ComposedChart>
      </ResponsiveContainer>
    </div>
  );
}

function tooltipFormatter(
  value: unknown,
  name: unknown,
  item: unknown
): [string, string] {
  const num = typeof value === "number" ? value : Number(value ?? 0);
  const dataKey = (item as { dataKey?: string })?.dataKey as SeriesKey | undefined;
  const datum = (item as { payload?: ChartDatum })?.payload;

  let display = formatTokens(num);
  if (datum && dataKey) {
    const pct =
      dataKey === "cache"
        ? datum.cachePct
        : dataKey === "input"
          ? datum.inputPct
          : dataKey === "output"
            ? datum.outputPct
            : undefined;
    if (pct !== undefined) display = `${display} (${pct}%)`;
  }

  return [display, String(name)];
}

function compactNumber(value: number): string {
  if (Math.abs(value) >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (Math.abs(value) >= 1_000) return `${(value / 1_000).toFixed(1)}k`;
  return String(value);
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
