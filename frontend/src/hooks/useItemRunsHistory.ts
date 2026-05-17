import { useQuery } from "@tanstack/react-query";

import { getItemRunsHistory } from "@/api";

// #123: fetch all past impl + QA runs for a single item, shown below the
// header card in MetricsDetailPage. Stale after 30s; no window-focus refetch
// since the history doesn't change frequently.
export function useItemRunsHistory(itemId: string | undefined) {
  return useQuery({
    queryKey: ["metrics", "item-history", itemId],
    enabled: !!itemId,
    queryFn: () => getItemRunsHistory(itemId as string),
    staleTime: 30_000,
    refetchOnWindowFocus: false,
  });
}
