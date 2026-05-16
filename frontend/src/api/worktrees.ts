import { apiClient } from "./client";
import {
  addResponseSchema,
  cloneResponseSchema,
  worktreesResponseSchema,
  type AddResult,
  type CloneResult,
  type WorktreeRow,
} from "@/schemas";

export async function listWorktrees(repo?: string): Promise<WorktreeRow[]> {
  const search = repo ? `?repo=${encodeURIComponent(repo)}` : "";
  const json = await apiClient.get(`api/worktrees${search}`).json();
  return worktreesResponseSchema.parse(json).data;
}

export interface CloneOptions {
  signal?: AbortSignal;
}

export interface CloneOutcome {
  result: CloneResult;
  created: boolean;
}

// cloneWorktree returns { created } so the UI can distinguish a fresh
// clone (201) from idempotent "main already exists" (200). The HTTP
// response status carries that, but ky's .json() throws away the status,
// so we use the .raw fetch path and pull both pieces of info.
export async function cloneWorktree(
  repo: string,
  opts: CloneOptions = {}
): Promise<CloneOutcome> {
  const res = await apiClient.post("api/worktrees/clone", {
    json: { repo },
    signal: opts.signal,
  });
  const body = cloneResponseSchema.parse(await res.json());
  return { result: body.data, created: res.status === 201 };
}

export interface AddOptions {
  signal?: AbortSignal;
}

export async function addWorktree(
  issueURL: string,
  opts: AddOptions = {}
): Promise<AddResult> {
  const res = await apiClient.post("api/worktrees", {
    json: { issue_url: issueURL },
    signal: opts.signal,
  });
  return addResponseSchema.parse(await res.json()).data;
}

export async function removeWorktree(path: string): Promise<void> {
  await apiClient.delete("api/worktrees", { json: { path } });
}
