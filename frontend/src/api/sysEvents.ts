import { apiClient } from "./client";
import {
  sysEventsListResponseSchema,
  sysEventsSummaryResponseSchema,
  type SysEventsListResponse,
  type SysEventsSummaryResponse,
} from "@/schemas";

export interface SysEventsParams {
  since?: string;
  until?: string;
  op?: string;
  scope?: string;
  target_repo?: string;
  level?: string;
  limit?: number;
  offset?: number;
}

export async function listSysEvents(
  params: SysEventsParams = {}
): Promise<SysEventsListResponse> {
  const searchParams = new URLSearchParams();
  if (params.since) searchParams.set("since", params.since);
  if (params.until) searchParams.set("until", params.until);
  if (params.op) searchParams.set("op", params.op);
  if (params.scope) searchParams.set("scope", params.scope);
  if (params.target_repo) searchParams.set("target_repo", params.target_repo);
  if (params.level) searchParams.set("level", params.level);
  if (params.limit != null) searchParams.set("limit", String(params.limit));
  if (params.offset != null) searchParams.set("offset", String(params.offset));

  const qs = searchParams.toString();
  const path = qs ? `api/sys-events?${qs}` : "api/sys-events";
  const json = await apiClient.get(path).json();
  return sysEventsListResponseSchema.parse(json);
}

export interface SysEventsSummaryParams {
  /** Relative window like "1h", "15m". Ignored when both `from` and `to` are set. */
  window?: string;
  /** RFC3339 start. Requires `to`. */
  from?: string;
  /** RFC3339 end. Requires `from`. */
  to?: string;
}

export async function getSysEventsSummary(
  params: SysEventsSummaryParams = {}
): Promise<SysEventsSummaryResponse> {
  const search = new URLSearchParams();
  if (params.from && params.to) {
    search.set("from", params.from);
    search.set("to", params.to);
  } else {
    search.set("window", params.window ?? "1h");
  }
  const json = await apiClient.get(`api/sys-events/summary?${search.toString()}`).json();
  return sysEventsSummaryResponseSchema.parse(json);
}
