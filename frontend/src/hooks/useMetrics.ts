import { useQuery } from "@tanstack/react-query";
import {
  listMetrics,
  getMetric,
  aggregateMetrics,
  type MetricsListParams,
  type MetricsAggregateParams,
} from "@/api";

export function useMetricsList(params: MetricsListParams) {
  return useQuery({
    queryKey: ["metrics", "list", params],
    queryFn: () => listMetrics(params),
    placeholderData: (previous) => previous,
  });
}

export function useMetric(itemId: string | undefined) {
  return useQuery({
    queryKey: ["metrics", "detail", itemId],
    queryFn: () => getMetric(itemId as string),
    enabled: Boolean(itemId),
  });
}

export function useMetricsAggregate(params: MetricsAggregateParams) {
  return useQuery({
    queryKey: ["metrics", "aggregate", params],
    queryFn: () => aggregateMetrics(params),
    placeholderData: (previous) => previous,
  });
}

const FACET_FETCH_LIMIT = 500;

export function useMetricsFacets() {
  return useQuery({
    queryKey: ["metrics", "facets"],
    queryFn: () => listMetrics({ limit: FACET_FETCH_LIMIT }),
    staleTime: 1000 * 60 * 5,
    select: (response) => {
      const repos = new Set<string>();
      const issueKinds = new Set<string>();
      const models = new Set<string>();
      for (const row of response.data) {
        if (row.repo) repos.add(row.repo);
        if (row.issue_kind) issueKinds.add(row.issue_kind);
        if (row.model) models.add(row.model);
      }
      return {
        repos: [...repos].sort(),
        issueKinds: [...issueKinds].sort(),
        models: [...models].sort(),
      };
    },
  });
}
