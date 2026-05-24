import type { AggRow, AggregateGroupBy } from "@/schemas";

const MAX_CATEGORY_ROWS = 10;

export interface ChartDatum {
  key: string;
  label: string;
  input: number;
  output: number;
  cache: number;
  inputPct: number;
  outputPct: number;
  cachePct: number;
}

function formatKey(key: string, groupBy: AggregateGroupBy): string {
  if (groupBy !== "day") return key || "(unknown)";
  const date = new Date(key);
  if (Number.isNaN(date.getTime())) return key;
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${month}/${day}`;
}

function withPcts(
  datum: Omit<ChartDatum, "inputPct" | "outputPct" | "cachePct">
): ChartDatum {
  const total = datum.input + datum.output + datum.cache;
  if (total === 0) return { ...datum, inputPct: 0, outputPct: 0, cachePct: 0 };
  return {
    ...datum,
    inputPct: Math.round((datum.input / total) * 100),
    outputPct: Math.round((datum.output / total) * 100),
    cachePct: Math.round((datum.cache / total) * 100),
  };
}

export function buildChartData(rows: AggRow[], groupBy: AggregateGroupBy): ChartDatum[] {
  const mapped: ChartDatum[] = rows.map((row) =>
    withPcts({
      key: row.key,
      label: formatKey(row.key, groupBy),
      input: row.input_tokens,
      output: row.output_tokens,
      cache: row.cache_read + row.cache_write,
    })
  );

  if (groupBy === "day") {
    return mapped.sort((a, b) => a.key.localeCompare(b.key));
  }

  const sorted = mapped
    .map((d) => ({ datum: d, total: d.input + d.output + d.cache }))
    .sort((a, b) => b.total - a.total);

  if (sorted.length <= MAX_CATEGORY_ROWS) {
    return sorted.map((s) => s.datum);
  }

  const top = sorted.slice(0, MAX_CATEGORY_ROWS).map((s) => s.datum);
  const rest = sorted.slice(MAX_CATEGORY_ROWS).map((s) => s.datum);
  const otherBase = rest.reduce(
    (acc, cur) => {
      acc.input += cur.input;
      acc.output += cur.output;
      acc.cache += cur.cache;
      return acc;
    },
    { input: 0, output: 0, cache: 0 }
  );

  return [
    ...top,
    withPcts({
      key: "__other__",
      label: `Other (${rest.length})`,
      ...otherBase,
    }),
  ];
}

export function buildSplitChartData(rows: AggRow[]): ChartDatum[] {
  const mapped = rows.map((row) =>
    withPcts({
      key: row.key,
      label: row.key || "(unknown)",
      input: row.input_tokens,
      output: row.output_tokens,
      cache: row.cache_read + row.cache_write,
    })
  );

  return mapped.sort((a, b) => {
    const totalA = a.input + a.output + a.cache;
    const totalB = b.input + b.output + b.cache;
    return totalB - totalA;
  });
}
