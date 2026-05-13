import { describe, it, expect } from "vitest";
import { buildChartData } from "./TokenChart.helpers";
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
});
