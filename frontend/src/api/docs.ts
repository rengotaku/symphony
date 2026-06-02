import { apiClient } from "./client";
import {
  docsTreeSchema,
  docFileSchema,
  type DocsTree,
  type DocFile,
} from "@/schemas/docs";

export async function listDocs(): Promise<DocsTree> {
  const json = await apiClient.get("api/docs").json();
  return docsTreeSchema.parse(json);
}

export async function getDocFile(path: string): Promise<DocFile> {
  const json = await apiClient
    .get(`api/docs/file?path=${encodeURIComponent(path)}`)
    .json();
  return docFileSchema.parse(json);
}
