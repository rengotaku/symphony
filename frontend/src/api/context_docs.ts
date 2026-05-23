import { apiClient } from "./client";
import {
  contextDocsListSchema,
  contextDocFileSchema,
  type ContextDocsList,
  type ContextDocFile,
} from "@/schemas/context_docs";

export async function listContextDocs(
  owner: string,
  repo: string,
  number: number
): Promise<ContextDocsList> {
  const json = await apiClient
    .get(
      `api/issues/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/${number}/context`
    )
    .json();
  return contextDocsListSchema.parse(json);
}

export async function getContextDocFile(
  owner: string,
  repo: string,
  number: number,
  name: string
): Promise<ContextDocFile> {
  const json = await apiClient
    .get(
      `api/issues/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/${number}/context/file?name=${encodeURIComponent(name)}`
    )
    .json();
  return contextDocFileSchema.parse(json);
}
