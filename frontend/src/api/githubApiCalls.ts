import { apiClient } from "./client";
import {
  githubApiCallsAggregateResponseSchema,
  type GitHubApiCallsAggregateResponse,
} from "@/schemas";

export interface GitHubApiCallsAggregateParams {
  from?: string;
  to?: string;
}

export async function aggregateGitHubApiCalls(
  params: GitHubApiCallsAggregateParams = {}
): Promise<GitHubApiCallsAggregateResponse> {
  const searchParams = new URLSearchParams();
  if (params.from) searchParams.set("from", params.from);
  if (params.to) searchParams.set("to", params.to);

  const qs = searchParams.toString();
  const path = qs
    ? `api/github-api-calls/aggregate?${qs}`
    : "api/github-api-calls/aggregate";
  const json = await apiClient.get(path).json();
  return githubApiCallsAggregateResponseSchema.parse(json);
}
