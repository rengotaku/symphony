import { useMemo } from "react";
import { Link, useSearchParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { MetricsFilters, type MetricsFiltersValue } from "@/components/MetricsFilters";
import { MetricsTable } from "@/components/MetricsTable";
import { Pagination } from "@/components/Pagination";
import { useMetricsFacets, useMetricsList, useActiveRuns } from "@/hooks";

const DEFAULT_LIMIT = 50;
const PAGE_SIZE_OPTIONS = [20, 50, 100];

function parseLimit(raw: string | null): number {
  const n = Number(raw);
  if (!Number.isFinite(n) || n <= 0) return DEFAULT_LIMIT;
  return PAGE_SIZE_OPTIONS.includes(n) ? n : DEFAULT_LIMIT;
}

function parseOffset(raw: string | null): number {
  const n = Number(raw);
  if (!Number.isFinite(n) || n < 0) return 0;
  return Math.floor(n);
}

export function MetricsListPage() {
  const [searchParams, setSearchParams] = useSearchParams();

  const filters: MetricsFiltersValue = useMemo(
    () => ({
      repo: searchParams.get("repo") ?? "",
      issue_kind: searchParams.get("issue_kind") ?? "",
      model: searchParams.get("model") ?? "",
      from: searchParams.get("from") ?? "",
      to: searchParams.get("to") ?? "",
    }),
    [searchParams]
  );
  const limit = parseLimit(searchParams.get("limit"));
  const offset = parseOffset(searchParams.get("offset"));

  const listParams = useMemo(
    () => ({
      repo: filters.repo || undefined,
      issue_kind: filters.issue_kind || undefined,
      model: filters.model || undefined,
      from: filters.from || undefined,
      to: filters.to || undefined,
      limit,
      offset,
    }),
    [filters, limit, offset]
  );

  const listQuery = useMetricsList(listParams);
  const facetsQuery = useMetricsFacets();
  const activeRunsQuery = useActiveRuns();

  const activeRunMap = useMemo<Map<string, string>>(() => {
    const map = new Map<string, string>();
    for (const run of activeRunsQuery.data ?? []) {
      map.set(run.item_id, run.run_id);
    }
    return map;
  }, [activeRunsQuery.data]);

  const updateParams = (next: Record<string, string>, resetOffset = true) => {
    setSearchParams((current) => {
      const merged = new URLSearchParams(current);
      for (const [key, value] of Object.entries(next)) {
        if (value === "" || value === undefined || value === null) {
          merged.delete(key);
        } else {
          merged.set(key, value);
        }
      }
      if (resetOffset) merged.delete("offset");
      return merged;
    });
  };

  const handleFiltersChange = (next: MetricsFiltersValue) => {
    updateParams({
      repo: next.repo,
      issue_kind: next.issue_kind,
      model: next.model,
      from: next.from,
      to: next.to,
    });
  };

  const handleLimitChange = (next: number) => {
    updateParams({ limit: String(next) });
  };

  const handleOffsetChange = (next: number) => {
    setSearchParams((current) => {
      const merged = new URLSearchParams(current);
      if (next <= 0) {
        merged.delete("offset");
      } else {
        merged.set("offset", String(next));
      }
      return merged;
    });
  };

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">History runs</h1>
          <p className="mt-1 text-xs text-muted-foreground">
            Flow runs (metrics DB).{" "}
            <Link
              to="/runs/history"
              className="text-primary underline-offset-2 hover:underline"
            >
              Logs
            </Link>{" "}
            には bot run を含む全件ログがあります。
          </p>
        </div>
      </header>

      <MetricsFilters
        value={filters}
        onChange={handleFiltersChange}
        options={{
          repos: facetsQuery.data?.repos ?? [],
          issueKinds: facetsQuery.data?.issueKinds ?? [],
          models: facetsQuery.data?.models ?? [],
        }}
        disabled={listQuery.isLoading}
      />

      {listQuery.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load metrics</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {listQuery.error instanceof Error
                ? listQuery.error.message
                : "Unknown error"}
            </span>
            <button
              type="button"
              onClick={() => listQuery.refetch()}
              className="rounded-md border border-current px-3 py-1 text-xs font-medium hover:bg-destructive/10"
            >
              Retry
            </button>
          </AlertDescription>
        </Alert>
      ) : listQuery.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : listQuery.data.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          No metrics found.
        </p>
      ) : (
        <>
          <MetricsTable rows={listQuery.data.data} activeRunMap={activeRunMap} />
          <Pagination
            limit={limit}
            offset={offset}
            total={listQuery.data.meta.total}
            pageSizeOptions={PAGE_SIZE_OPTIONS}
            onLimitChange={handleLimitChange}
            onOffsetChange={handleOffsetChange}
          />
        </>
      )}
    </div>
  );
}
