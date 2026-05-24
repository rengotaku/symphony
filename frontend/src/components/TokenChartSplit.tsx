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

import { formatTokens } from "@/lib/format";
import type { AggRow } from "@/schemas";
import { buildSplitChartData, type ChartDatum } from "./TokenChart.helpers";

const SERIES = [
  { key: "cache", label: "Cache", color: "#a855f7" },
  { key: "input", label: "Input", color: "#2563eb" },
  { key: "output", label: "Output", color: "#16a34a" },
] as const;

type SeriesKey = (typeof SERIES)[number]["key"];

interface TokenChartSplitProps {
  rows: AggRow[];
  groupBy: "model" | "repo";
}

export function TokenChartSplit({ rows }: TokenChartSplitProps) {
  const data = useMemo(() => buildSplitChartData(rows), [rows]);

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
    <div
      className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3"
      data-testid="token-chart-split"
    >
      {data.map((datum) => (
        <SplitChartCard key={datum.key} datum={datum} />
      ))}
    </div>
  );
}

function SplitChartCard({ datum }: { datum: ChartDatum }) {
  const chartData = [datum];
  const total = datum.input + datum.output + datum.cache;

  return (
    <div className="rounded-md border bg-card p-3" data-testid="split-chart-card">
      <p className="mb-1 truncate text-sm font-medium" title={datum.label}>
        {datum.label}
      </p>
      <p className="mb-2 text-xs text-muted-foreground">Total: {compactNumber(total)}</p>
      <div className="h-[180px]">
        <ResponsiveContainer width="100%" height="100%">
          <BarChart data={chartData} margin={{ top: 4, right: 8, bottom: 4, left: 4 }}>
            <CartesianGrid strokeDasharray="3 3" />
            <XAxis dataKey="label" hide />
            <YAxis tickFormatter={compactNumber} width={50} />
            <Tooltip formatter={tooltipFormatter} />
            <Legend />
            {SERIES.map((s) => (
              <Bar key={s.key} dataKey={s.key} fill={s.color} name={s.label} />
            ))}
          </BarChart>
        </ResponsiveContainer>
      </div>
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
