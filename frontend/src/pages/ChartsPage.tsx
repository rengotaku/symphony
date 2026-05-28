import { useEffect, useMemo } from "react";
import { useSearchParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { GroupByTabs } from "@/components/GroupByTabs";
import { GitHubApiChart } from "@/components/GitHubApiChart";
import { PeriodPicker } from "@/components/PeriodPicker";
import {
  presetRange,
  type PeriodPreset,
  type PeriodValue,
} from "@/components/PeriodPicker.helpers";
import { TokenChart } from "@/components/TokenChart";
import { TokenChartSplit } from "@/components/TokenChartSplit";
import { useMetricsAggregate, useGitHubApiCallsAggregate } from "@/hooks";
import { aggregateGroupBySchema, type AggregateGroupBy } from "@/schemas";
import type { RateLimitRow } from "@/schemas";

const DEFAULT_PRESET: PeriodPreset = "7d";
const DEFAULT_GROUP_BY: AggregateGroupBy = "day";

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

function formatResetIn(resetAt: string): string {
  if (!resetAt) return "—";
  const diff = new Date(resetAt).getTime() - Date.now();
  if (diff <= 0) return "まもなく";
  const mins = Math.ceil(diff / 60_000);
  return mins >= 60 ? `${Math.floor(mins / 60)}h ${mins % 60}m 後` : `${mins}m 後`;
}

function RateLimitBar({ row }: { row: RateLimitRow }) {
  const pct = row.limit > 0 ? (row.remaining / row.limit) * 100 : 100;
  const isLow = pct < 10;
  return (
    <div className="flex items-center gap-3">
      <span className="w-16 font-mono text-xs">{row.resource}</span>
      <div className="relative h-2 w-32 overflow-hidden rounded-full bg-muted">
        <div
          className={`h-full rounded-full transition-all ${isLow ? "bg-destructive" : "bg-primary"}`}
          style={{ width: `${Math.max(0, Math.min(100, pct))}%` }}
        />
      </div>
      <span
        className={`font-mono text-xs ${isLow ? "font-semibold text-destructive" : ""}`}
      >
        {row.remaining.toLocaleString()} / {row.limit.toLocaleString()}
      </span>
      <span className="text-xs text-muted-foreground">
        ({formatResetIn(row.reset_at)} リセット)
      </span>
    </div>
  );
}

export function ChartsPage() {
  const [searchParams, setSearchParams] = useSearchParams();

  const groupBy = parseGroupBy(searchParams.get("groupBy"));
  const preset = parsePreset(searchParams.get("preset"));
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

  const githubApiCallsQuery = useGitHubApiCallsAggregate({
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

  const handlePeriodChange = (next: PeriodValue) => {
    updateParams({
      preset: next.preset,
      from: next.from || undefined,
      to: next.to || undefined,
    });
  };

  const rateLimits = githubApiCallsQuery.data?.rate_limit ?? [];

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
      ) : groupBy === "day" ? (
        <TokenChart rows={aggregateQuery.data.data} groupBy={groupBy} />
      ) : (
        <TokenChartSplit rows={aggregateQuery.data.data} groupBy={groupBy} />
      )}

      <section className="space-y-3">
        <header className="space-y-1">
          <h2 className="text-lg font-semibold tracking-tight">GitHub API calls</h2>
          <p className="text-sm text-muted-foreground">
            Number of <code>gh</code> CLI invocations per day in the selected period.
          </p>
        </header>

        {rateLimits.length > 0 && (
          <div className="rounded-md border bg-card p-3 space-y-1.5">
            <p className="text-xs font-medium text-muted-foreground">Rate Limit (最新スナップショット)</p>
            {rateLimits.map((r) => (
              <RateLimitBar key={r.resource} row={r} />
            ))}
          </div>
        )}

        {githubApiCallsQuery.isError ? (
          <Alert variant="destructive">
            <AlertTitle>Failed to load GitHub API calls</AlertTitle>
            <AlertDescription className="flex items-center justify-between gap-3">
              <span className="break-all">
                {githubApiCallsQuery.error instanceof Error
                  ? githubApiCallsQuery.error.message
                  : "Unknown error"}
              </span>
              <button
                type="button"
                onClick={() => githubApiCallsQuery.refetch()}
                className="rounded-md border border-current px-3 py-1 text-xs font-medium hover:bg-destructive/10"
              >
                Retry
              </button>
            </AlertDescription>
          </Alert>
        ) : githubApiCallsQuery.isPending ? (
          <p className="text-sm text-muted-foreground" role="status">
            Loading…
          </p>
        ) : (
          <GitHubApiChart rows={githubApiCallsQuery.data.data} />
        )}
      </section>
    </div>
  );
}
