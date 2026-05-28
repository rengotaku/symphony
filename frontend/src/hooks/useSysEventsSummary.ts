import { useQuery } from "@tanstack/react-query";
import { getSysEventsSummary, type SysEventsSummaryParams } from "@/api";

export function useSysEventsSummary(params: SysEventsSummaryParams = {}) {
  return useQuery({
    queryKey: ["sys-events-summary", params],
    queryFn: () => getSysEventsSummary(params),
    refetchInterval: 30_000,
    placeholderData: (previous) => previous,
  });
}
