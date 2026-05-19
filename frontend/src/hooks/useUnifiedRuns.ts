import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";

import { listActiveRuns, listHistoryRuns, type HistoryListParams } from "@/api";

const ACTIVE_POLL_MS = 5_000;
const HISTORY_POLL_MS = 30_000;

// UnifiedRun is a UI-level aggregate that merges ActiveRun and HistoryRun into
// a single shape so the unified list can render both in one table. Active runs
// take priority when the same run_id appears in both sources (overlap period).
export interface UnifiedRun {
  id: string;
  item_id: string;
  kind: string;
  status: "active" | "completed";
  source: string;
  started_at: string;
  updated_at: string;
  attempt: number;
}

export interface UnifiedRunsParams {
  kind?: "flow" | "bot" | "all";
  repo?: string;
  q?: string;
  from?: string;
  to?: string;
  status?: "all" | "active" | "completed";
}

export function useUnifiedRuns({
  kind,
  repo,
  q,
  from,
  to,
  status,
}: UnifiedRunsParams = {}) {
  const historyApiParams: HistoryListParams = {
    kind: kind && kind !== "all" ? kind : undefined,
    repo: repo || undefined,
    q: q || undefined,
    from: from || undefined,
    to: to || undefined,
    limit: 200,
    groupBy: "item",
  };

  const activeQuery = useQuery({
    queryKey: ["runs", "active"],
    queryFn: listActiveRuns,
    refetchInterval: ACTIVE_POLL_MS,
    refetchOnWindowFocus: true,
    staleTime: 0,
  });

  const historyQuery = useQuery({
    queryKey: ["runs", "history", historyApiParams],
    queryFn: () => listHistoryRuns(historyApiParams),
    refetchInterval: HISTORY_POLL_MS,
    refetchOnWindowFocus: false,
    staleTime: 5_000,
  });

  const data = useMemo(() => {
    const map = new Map<string, UnifiedRun>();

    // History runs first (lower priority)
    if (historyQuery.data?.data) {
      for (const run of historyQuery.data.data) {
        map.set(run.id, {
          id: run.id,
          item_id: run.item_id,
          kind: run.kind,
          status: "completed",
          source: run.source,
          started_at: run.started_at,
          updated_at: run.ended_at,
          attempt: run.attempt,
        });
      }
    }

    // Active runs override history entries for the same run_id
    if (activeQuery.data) {
      for (const run of activeQuery.data) {
        // Apply client-side filters: history filters are sent to the API
        if (kind && kind !== "all" && run.kind !== kind) continue;
        if (q && !run.run_id.includes(q) && !run.item_id.includes(q)) continue;

        map.set(run.run_id, {
          id: run.run_id,
          item_id: run.item_id,
          kind: run.kind,
          status: "active",
          source: run.item_id,
          started_at: run.started_at,
          updated_at: run.log_modified_at,
          attempt: run.attempt,
        });
      }
    }

    let runs = Array.from(map.values());

    if (status === "active") {
      runs = runs.filter((r) => r.status === "active");
    } else if (status === "completed") {
      runs = runs.filter((r) => r.status === "completed");
    }

    return runs.sort((a, b) => {
      const ta = new Date(a.updated_at).getTime();
      const tb = new Date(b.updated_at).getTime();
      if (isNaN(tb) && isNaN(ta)) return 0;
      if (isNaN(tb)) return -1;
      if (isNaN(ta)) return 1;
      return tb - ta;
    });
  }, [activeQuery.data, historyQuery.data, kind, q, status]);

  return {
    data,
    isLoading: activeQuery.isPending && historyQuery.isPending,
    activeError: activeQuery.isError ? activeQuery.error : null,
    historyError: historyQuery.isError ? historyQuery.error : null,
    isFetching: activeQuery.isFetching || historyQuery.isFetching,
    refetchActive: activeQuery.refetch,
    refetchHistory: historyQuery.refetch,
  };
}
