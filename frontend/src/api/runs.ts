import { apiClient } from "./client";
import { API_BASE_URL } from "./baseUrl";
import {
  activeRunsResponseSchema,
  heartbeatResponseSchema,
  historyRunsResponseSchema,
  runInputResponseSchema,
  type ActiveRun,
  type Heartbeat,
  type HistoryRun,
  type HistoryRunsResponse,
} from "@/schemas";

export async function listActiveRuns(): Promise<ActiveRun[]> {
  const json = await apiClient.get("api/runs").json();
  return activeRunsResponseSchema.parse(json).data;
}

export async function getRunHeartbeat(runId: string): Promise<Heartbeat> {
  const json = await apiClient
    .get(`api/runs/${encodeURIComponent(runId)}/heartbeat`)
    .json();
  return heartbeatResponseSchema.parse(json).data;
}

export async function getRunInput(runId: string): Promise<string> {
  const json = await apiClient
    .get(`api/runs/${encodeURIComponent(runId)}/input`)
    .json();
  return runInputResponseSchema.parse(json).data.input;
}

export function runLogStreamURL(runId: string, since = 0): string {
  const base = API_BASE_URL.replace(/\/$/, "");
  const path = `/api/runs/${encodeURIComponent(runId)}/log`;
  return since > 0 ? `${base}${path}?since=${since}` : `${base}${path}`;
}

// #86 history view ----------------------------------------------------------

export interface HistoryListParams {
  kind?: "flow" | "bot" | "all";
  repo?: string;
  q?: string;
  from?: string;
  to?: string;
  limit?: number;
  offset?: number;
  // groupBy="item" sorts by (itemID ASC, startedAt DESC) to cluster retries (#121).
  groupBy?: string;
}

export async function listHistoryRuns(
  params: HistoryListParams = {}
): Promise<HistoryRunsResponse> {
  const search = new URLSearchParams();
  if (params.kind && params.kind !== "all") search.set("kind", params.kind);
  if (params.repo) search.set("repo", params.repo);
  if (params.q) search.set("q", params.q);
  if (params.from) search.set("from", params.from);
  if (params.to) search.set("to", params.to);
  if (params.limit != null) search.set("limit", String(params.limit));
  if (params.offset != null) search.set("offset", String(params.offset));
  if (params.groupBy) search.set("group_by", params.groupBy);
  const qs = search.toString();
  const url = qs ? `api/runs/history?${qs}` : "api/runs/history";
  const json = await apiClient.get(url).json();
  return historyRunsResponseSchema.parse(json);
}

export async function getHistoryLog(id: string): Promise<string> {
  return apiClient.get(`api/runs/history/${encodeURIComponent(id)}/log`).text();
}

export async function getHistoryEvents(id: string): Promise<string> {
  return apiClient.get(`api/runs/history/${encodeURIComponent(id)}/events`).text();
}

export type { HistoryRun };
