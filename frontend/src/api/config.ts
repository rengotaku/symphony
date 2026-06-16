import { apiClient } from "./client";
import {
  configSchemaResponseSchema,
  configValuesSchema,
  configStatusSchema,
  addProjectResponseSchema,
  type ConfigSchemaResponse,
  type ConfigValues,
  type ConfigStatus,
  type AddProjectResponse,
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

export async function postProjectFromURL(
  projectURL: string
): Promise<AddProjectResponse> {
  const json = await apiClient
    .post("api/config/projects", { json: { project_url: projectURL } })
    .json();
  return addProjectResponseSchema.parse(json);
}
