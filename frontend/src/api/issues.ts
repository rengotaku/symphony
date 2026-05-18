import { apiClient } from "./client";
import {
  issueDetailSchema,
  issuesListResponseSchema,
  type IssueDetail,
  type IssueSummary,
} from "@/schemas";

export async function listIssues(): Promise<IssueSummary[]> {
  const json = await apiClient.get("api/issues").json();
  return issuesListResponseSchema.parse(json).data;
}

export async function getIssueDetail(
  owner: string,
  repo: string,
  number: number
): Promise<IssueDetail> {
  const path = `api/issues/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/${number}`;
  const json = await apiClient.get(path).json();
  return issueDetailSchema.parse(json);
}
