import { useEffect, useMemo } from "react";
import { useSearchParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { ChartTypeToggle, type ChartType } from "@/components/ChartTypeToggle";
import { GroupByTabs } from "@/components/GroupByTabs";
import { PeriodPicker } from "@/components/PeriodPicker";
import {
  presetRange,
  type PeriodPreset,
  type PeriodValue,
} from "@/components/PeriodPicker.helpers";
import { TokenChart } from "@/components/TokenChart";
import { useMetricsAggregate } from "@/hooks";
import { aggregateGroupBySchema, type AggregateGroupBy } from "@/schemas";

const DEFAULT_PRESET: PeriodPreset = "7d";
const DEFAULT_GROUP_BY: AggregateGroupBy = "day";
const DEFAULT_CHART_TYPE: ChartType = "stacked-bar";

const PRESET_VALUES: PeriodPreset[] = ["7d", "30d", "90d", "custom"];

function parseGroupBy(raw: string | null): AggregateGroupBy {
  const parsed = aggregateGroupBySchema.safeParse(raw ?? undefined);
  return parsed.success ? parsed.data : DEFAULT_GROUP_BY;
}

function parsePreset(raw: string | null): PeriodPreset {
  if (raw && (PRESET_VALUES as string[]).includes(raw)) {
    return raw as PeriodPreset;
  }
  return DEFAULT_PRESET;
}

function parseChartType(raw: string | null): ChartType {
  return raw === "line" ? "line" : DEFAULT_CHART_TYPE;
}

export function ChartsPage() {
  const [searchParams, setSearchParams] = useSearchParams();

  const groupBy = parseGroupBy(searchParams.get("groupBy"));
  const preset = parsePreset(searchParams.get("preset"));
  const chartType = parseChartType(searchParams.get("type"));
  const fromParam = searchParams.get("from") ?? "";
  const toParam = searchParams.get("to") ?? "";

  // When preset is non-custom and from/to are missing, compute them.
  const effectiveRange = useMemo(() => {
    if (preset !== "custom") return presetRange(preset);
    return { from: fromParam, to: toParam };
  }, [preset, fromParam, toParam]);

  useEffect(() => {
    if (preset === "custom") return;
    if (fromParam && toParam) return;
    setSearchParams(
      (current) => {
        const merged = new URLSearchParams(current);
        merged.set("from", effectiveRange.from);
        merged.set("to", effectiveRange.to);
        return merged;
      },
      { replace: true }
    );
  }, [preset, fromParam, toParam, effectiveRange, setSearchParams]);

  const period: PeriodValue = {
    preset,
    from: effectiveRange.from,
    to: effectiveRange.to,
  };

  const aggregateQuery = useMetricsAggregate({
    groupBy,
    from: effectiveRange.from || undefined,
    to: effectiveRange.to || undefined,
  });

  const updateParams = (next: Record<string, string | undefined>) => {
    setSearchParams((current) => {
      const merged = new URLSearchParams(current);
      for (const [key, value] of Object.entries(next)) {
        if (value === undefined || value === "") merged.delete(key);
        else merged.set(key, value);
      }
      return merged;
    });
  };

  const handleGroupByChange = (next: AggregateGroupBy) => {
    updateParams({ groupBy: next });
  };

  const handleChartTypeChange = (next: ChartType) => {
    updateParams({ type: next === DEFAULT_CHART_TYPE ? undefined : next });
  };

  const handlePeriodChange = (next: PeriodValue) => {
    updateParams({
      preset: next.preset,
      from: next.from || undefined,
      to: next.to || undefined,
    });
  };

  const chartTypeDisabled = groupBy !== "day";

  return (
    <div className="space-y-6">
      <header className="space-y-1">
        <h1 className="text-2xl font-semibold tracking-tight">Token charts</h1>
        <p className="text-sm text-muted-foreground">
          Aggregated input / output / cache tokens by day, model, or repo.
        </p>
      </header>

      <section className="flex flex-wrap items-end justify-between gap-3 rounded-md border bg-card p-4">
        <div className="flex flex-wrap items-end gap-4">
          <div className="flex flex-col gap-1">
            <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
              Group by
            </span>
            <GroupByTabs value={groupBy} onChange={handleGroupByChange} />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
              Period
            </span>
            <PeriodPicker value={period} onChange={handlePeriodChange} />
          </div>
        </div>
        <div className="flex flex-col gap-1">
          <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
            Chart type
          </span>
          <ChartTypeToggle
            value={chartType}
            onChange={handleChartTypeChange}
            disabled={chartTypeDisabled}
          />
          {chartTypeDisabled && (
            <span className="text-xs text-muted-foreground">
              Bar chart is used for category groupings.
            </span>
          )}
        </div>
      </section>

      {aggregateQuery.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load aggregate</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {aggregateQuery.error instanceof Error
                ? aggregateQuery.error.message
                : "Unknown error"}
            </span>
            <button
              type="button"
              onClick={() => aggregateQuery.refetch()}
              className="rounded-md border border-current px-3 py-1 text-xs font-medium hover:bg-destructive/10"
            >
              Retry
            </button>
          </AlertDescription>
        </Alert>
      ) : aggregateQuery.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : (
        <TokenChart
          rows={aggregateQuery.data.data}
          groupBy={groupBy}
          chartType={groupBy === "day" ? chartType : "stacked-bar"}
        />
      )}
    </div>
  );
}
