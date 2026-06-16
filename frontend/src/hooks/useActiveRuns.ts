import { useQuery } from "@tanstack/react-query";

import { listActiveRuns, getRunHeartbeat, getRunInput } from "@/api";

const POLL_INTERVAL_MS = 5000;

export function useActiveRuns() {
  return useQuery({
    queryKey: ["runs", "active"],
    queryFn: listActiveRuns,
    refetchInterval: POLL_INTERVAL_MS,
    refetchOnWindowFocus: true,
    staleTime: 0,
  });
}

export function useRunHeartbeat(runId: string | undefined) {
  return useQuery({
    queryKey: ["runs", "heartbeat", runId],
    queryFn: () => getRunHeartbeat(runId as string),
    enabled: Boolean(runId),
    refetchInterval: POLL_INTERVAL_MS,
    staleTime: 0,
    retry: false,
  });
}

export function useRunInput(runId: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: ["runs", "input", runId],
    queryFn: () => getRunInput(runId as string),
    enabled: Boolean(runId) && enabled,
    staleTime: Infinity,
    retry: false,
  });
}
