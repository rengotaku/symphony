import { apiClient } from "./client";
import {
  configSchemaResponseSchema,
  configValuesSchema,
  configStatusSchema,
  type ConfigSchemaResponse,
  type ConfigValues,
  type ConfigStatus,
} from "@/schemas/config";

export async function getConfigSchema(): Promise<ConfigSchemaResponse> {
  const json = await apiClient.get("api/config/schema").json();
  return configSchemaResponseSchema.parse(json);
}

export async function getConfig(): Promise<ConfigValues> {
  const json = await apiClient.get("api/config").json();
  return configValuesSchema.parse(json);
}

export async function postConfig(
  data: Record<string, unknown>
): Promise<{ status: string; restarting: boolean }> {
  return apiClient
    .post("api/config", { json: data })
    .json<{ status: string; restarting: boolean }>();
}

export async function getConfigStatus(): Promise<ConfigStatus> {
  const json = await apiClient.get("api/config/status").json();
  return configStatusSchema.parse(json);
}
