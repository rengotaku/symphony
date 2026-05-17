import { apiClient } from "./client";
import {
  metricsListResponseSchema,
  metricDetailResponseSchema,
  aggregateResponseSchema,
  itemHistoryResponseSchema,
  type MetricsListResponse,
  type MetricDetail,
  type AggregateResponse,
  type AggregateGroupBy,
  type ItemHistoryResponse,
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

export interface MetricsAggregateParams {
  groupBy: AggregateGroupBy;
  repo?: string;
  issue_kind?: string;
  model?: string;
  from?: string;
  to?: string;
}

function toSearchParams(
  params: Record<string, string | number | undefined | null>
): URLSearchParams {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === "") continue;
    search.set(key, String(value));
  }
  return search;
}

function asRecord(params: object): Record<string, string | number | undefined | null> {
  return params as Record<string, string | number | undefined | null>;
}

export async function listMetrics(
  params: MetricsListParams = {}
): Promise<MetricsListResponse> {
  const search = toSearchParams(asRecord(params));
  const json = await apiClient.get("api/metrics", { searchParams: search }).json();
  return metricsListResponseSchema.parse(json);
}

export async function getMetric(itemId: string): Promise<MetricDetail> {
  const json = await apiClient.get(`api/metrics/${encodeURIComponent(itemId)}`).json();
  return metricDetailResponseSchema.parse(json).data;
}

// #123 item history: past impl + QA runs for /runs/:itemId detail page.
export async function getItemRunsHistory(itemId: string): Promise<ItemHistoryResponse> {
  const json = await apiClient
    .get(`api/metrics/${encodeURIComponent(itemId)}/history`)
    .json();
  return itemHistoryResponseSchema.parse(json);
}

export async function aggregateMetrics(
  params: MetricsAggregateParams
): Promise<AggregateResponse> {
  const search = toSearchParams(asRecord(params));
  const json = await apiClient
    .get("api/metrics/aggregate", { searchParams: search })
    .json();
  return aggregateResponseSchema.parse(json);
}
