import { useQuery } from "@tanstack/react-query";

import {
  getHistoryEvents,
  getHistoryLog,
  listHistoryRuns,
  type HistoryListParams,
} from "@/api";

// #86 history view. The list is polled at a much lower cadence than
// the live view (30 s) since past runs do not change frequently — new
// rows appear only when a daemon writes a fresh log file. The detail
// log/events queries are one-shot fetches: past runs are immutable.

const LIST_REFETCH_MS = 30_000;

export function useHistoryRuns(params: HistoryListParams) {
  return useQuery({
    queryKey: ["runs", "history", params],
    queryFn: () => listHistoryRuns(params),
    refetchInterval: LIST_REFETCH_MS,
    refetchOnWindowFocus: false,
    staleTime: 5_000,
  });
}

export function useHistoryLog(id: string | undefined) {
  return useQuery({
    queryKey: ["runs", "history", "log", id],
    queryFn: () => getHistoryLog(id as string),
    enabled: Boolean(id),
    staleTime: Infinity,
    retry: false,
  });
}

export function useHistoryEvents(id: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: ["runs", "history", "events", id],
    queryFn: () => getHistoryEvents(id as string),
    enabled: Boolean(id) && enabled,
    staleTime: Infinity,
    retry: false,
  });
}
