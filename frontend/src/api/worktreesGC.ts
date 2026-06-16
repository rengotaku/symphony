import { apiClient } from "./client";
import {
  gcCandidatesResponseSchema,
  gcHistoryResponseSchema,
  gcRemoveAllResponseSchema,
  gcScanResponseSchema,
  type GCCandidatesResponse,
  type GCHistoryResponse,
  type GCRemoveAllResponse,
  type GCScanResponse,
} from "@/schemas";

export async function listGCCandidates(): Promise<GCCandidatesResponse> {
  const json = await apiClient.get("api/worktrees/gc/candidates").json();
  return gcCandidatesResponseSchema.parse(json);
}

export async function triggerGCScan(): Promise<GCScanResponse> {
  const json = await apiClient.post("api/worktrees/gc/scan").json();
  return gcScanResponseSchema.parse(json);
}

export interface GCHistoryParams {
  limit?: number;
  offset?: number;
}

export async function listGCHistory(
  params: GCHistoryParams = {}
): Promise<GCHistoryResponse> {
  const search = new URLSearchParams();
  if (params.limit != null) search.set("limit", String(params.limit));
  if (params.offset != null) search.set("offset", String(params.offset));
  const qs = search.toString();
  const path = qs ? `api/worktrees/gc/history?${qs}` : "api/worktrees/gc/history";
  const json = await apiClient.get(path).json();
  return gcHistoryResponseSchema.parse(json);
}

export async function removeAllGCCandidates(
  paths: string[]
): Promise<GCRemoveAllResponse> {
  const json = await apiClient
    .post("api/worktrees/gc/remove-all", { json: { paths } })
    .json();
  return gcRemoveAllResponseSchema.parse(json);
}
