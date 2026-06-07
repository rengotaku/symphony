import { apiClient } from "./client";
import { buildInfoSchema, type BuildInfo } from "@/schemas/buildInfo";

export async function getBuildInfo(): Promise<BuildInfo> {
  const json = await apiClient.get("api/buildinfo").json();
  return buildInfoSchema.parse(json);
}
