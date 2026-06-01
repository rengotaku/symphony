import { apiClient } from "./client";
import {
  detectionEventsListResponseSchema,
  type DetectionEventsListResponse,
} from "@/schemas";

export interface DetectionEventsParams {
  kind?: string;
  thread_key?: string;
  since?: string;
  until?: string;
  min_lag_ms?: number;
  exclude_synthetic?: boolean;
  // skip_reason filter (#517): "" = all, "__none__" = no skip_reason, or a specific reason value.
  skip_reason?: string;
  // when true, rows with skip_reason="no_mention" are excluded (#579)
  exclude_no_mention?: boolean;
  limit?: number;
  offset?: number;
}

export async function listDetectionEvents(
  params: DetectionEventsParams = {}
): Promise<DetectionEventsListResponse> {
  const searchParams = new URLSearchParams();
  if (params.kind) searchParams.set("kind", params.kind);
  if (params.thread_key) searchParams.set("thread_key", params.thread_key);
  if (params.since) searchParams.set("since", params.since);
  if (params.until) searchParams.set("until", params.until);
  if (params.min_lag_ms != null)
    searchParams.set("min_lag_ms", String(params.min_lag_ms));
  if (params.exclude_synthetic) searchParams.set("exclude_synthetic", "true");
  if (params.exclude_no_mention) searchParams.set("exclude_no_mention", "true");
  if (params.skip_reason != null && params.skip_reason !== "")
    searchParams.set("skip_reason", params.skip_reason);
  if (params.limit != null) searchParams.set("limit", String(params.limit));
  if (params.offset != null) searchParams.set("offset", String(params.offset));

  const qs = searchParams.toString();
  const path = qs ? `api/detection-events?${qs}` : "api/detection-events";
  const json = await apiClient.get(path).json();
  return detectionEventsListResponseSchema.parse(json);
}
