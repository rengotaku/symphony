import { apiClient } from "./client";
import {
  metricsListResponseSchema,
  metricDetailResponseSchema,
  type MetricsListResponse,
  type MetricDetail,
} from "@/schemas";

export interface MetricsListParams {
  repo?: string;
  issue_kind?: string;
  model?: string;
  from?: string;
  to?: string;
  limit?: number;
  offset?: number;
}

function toSearchParams(params: MetricsListParams): URLSearchParams {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === "") continue;
    search.set(key, String(value));
  }
  return search;
}

export async function listMetrics(
  params: MetricsListParams = {}
): Promise<MetricsListResponse> {
  const search = toSearchParams(params);
  const json = await apiClient.get("api/metrics", { searchParams: search }).json();
  return metricsListResponseSchema.parse(json);
}

export async function getMetric(itemId: string): Promise<MetricDetail> {
  const json = await apiClient.get(`api/metrics/${encodeURIComponent(itemId)}`).json();
  return metricDetailResponseSchema.parse(json).data;
}
