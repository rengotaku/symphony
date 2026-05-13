import { apiClient } from "./client";
import {
  activeRunsResponseSchema,
  heartbeatResponseSchema,
  type ActiveRun,
  type Heartbeat,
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

const API_BASE_URL = import.meta.env.VITE_API_BASE_URL ?? "http://localhost:8080";

export function runLogStreamURL(runId: string, since = 0): string {
  const base = API_BASE_URL.replace(/\/$/, "");
  const path = `/api/runs/${encodeURIComponent(runId)}/log`;
  return since > 0 ? `${base}${path}?since=${since}` : `${base}${path}`;
}
