import { describe, it, expect } from "vitest";
import { buildChartData, buildSplitChartData } from "./TokenChart.helpers";
import type { AggRow } from "@/schemas";

function row(partial: Partial<AggRow>): AggRow {
  return {
    key: "k",
    runs: 0,
    input_tokens: 0,
    output_tokens: 0,
    cache_read: 0,
    cache_write: 0,
    ...partial,
  };
}

describe("buildChartData", () => {
  it("combines cache_read and cache_write into a single cache series", () => {
    const data = buildChartData(
      [row({ key: "2026-05-10", cache_read: 100, cache_write: 50 })],
      "day"
    );
    expect(data[0]).toMatchObject({ cache: 150 });
  });

  it("sorts day groupBy chronologically", () => {
    const data = buildChartData(
      [
        row({ key: "2026-05-12" }),
        row({ key: "2026-05-10" }),
        row({ key: "2026-05-11" }),
      ],
      "day"
    );
    expect(data.map((d) => d.key)).toEqual(["2026-05-10", "2026-05-11", "2026-05-12"]);
  });

  it("formats day key as MM/DD label", () => {
    const data = buildChartData([row({ key: "2026-05-10T00:00:00Z" })], "day");
    expect(data[0].label).toMatch(/^\d{2}\/\d{2}$/);
  });

  it("sorts model groupBy by total tokens descending", () => {
    const data = buildChartData(
      [
        row({ key: "a", input_tokens: 100, output_tokens: 0, cache_read: 0 }),
        row({ key: "b", input_tokens: 500, output_tokens: 0, cache_read: 0 }),
        row({ key: "c", input_tokens: 300, output_tokens: 0, cache_read: 0 }),
      ],
      "model"
    );
    expect(data.map((d) => d.key)).toEqual(["b", "c", "a"]);
  });

  it("aggregates rows beyond the top 10 into 'Other'", () => {
    const rows: AggRow[] = Array.from({ length: 12 }, (_, i) =>
      row({ key: `m${i}`, input_tokens: i + 1 })
    );
    const data = buildChartData(rows, "model");
    expect(data.length).toBe(11);
    const other = data[data.length - 1];
    expect(other.key).toBe("__other__");
    expect(other.label).toMatch(/^Other \(2\)$/);
    // The bottom two rows: m0 (1) + m1 (2) = 3
    expect(other.input).toBe(3);
  });

  it("includes percentage fields for day groupBy", () => {
    const data = buildChartData(
      [
        row({
          key: "2026-05-10",
          input_tokens: 100,
          output_tokens: 200,
          cache_read: 50,
          cache_write: 50,
        }),
      ],
      "day"
    );
    // total = 400, inputPct=25, outputPct=50, cachePct=25
    expect(data[0]).toMatchObject({ inputPct: 25, outputPct: 50, cachePct: 25 });
  });

  it("sets percentages to 0 when total is 0", () => {
    const data = buildChartData([row({ key: "2026-05-10" })], "day");
    expect(data[0]).toMatchObject({ inputPct: 0, outputPct: 0, cachePct: 0 });
  });
});

describe("buildSplitChartData", () => {
  it("returns all rows without a TOP 10 limit", () => {
    const rows: AggRow[] = Array.from({ length: 15 }, (_, i) =>
      row({ key: `m${i}`, input_tokens: i + 1 })
    );
    expect(buildSplitChartData(rows)).toHaveLength(15);
  });

  it("sorts by total tokens descending", () => {
    const data = buildSplitChartData([
      row({ key: "a", input_tokens: 100 }),
      row({ key: "b", input_tokens: 500 }),
      row({ key: "c", input_tokens: 300 }),
    ]);
    expect(data.map((d) => d.key)).toEqual(["b", "c", "a"]);
  });

  it("uses (unknown) label for an empty key", () => {
    const data = buildSplitChartData([row({ key: "" })]);
    expect(data[0].label).toBe("(unknown)");
  });

  it("uses the key itself as the label", () => {
    const data = buildSplitChartData([row({ key: "claude-sonnet-4-6" })]);
    expect(data[0].label).toBe("claude-sonnet-4-6");
  });

  it("includes percentage fields", () => {
    const data = buildSplitChartData([
      row({
        key: "m",
        input_tokens: 100,
        output_tokens: 200,
        cache_read: 50,
        cache_write: 50,
      }),
    ]);
    // total = 400
    expect(data[0]).toMatchObject({ inputPct: 25, outputPct: 50, cachePct: 25 });
  });

  it("combines cache_read and cache_write into cache field", () => {
    const data = buildSplitChartData([
      row({ key: "m", cache_read: 80, cache_write: 20 }),
    ]);
    expect(data[0].cache).toBe(100);
  });
});
