import { apiClient } from "./client";
import {
  issueDetailSchema,
  issuesListResponseSchema,
  type IssueDetail,
  type IssuesListMeta,
} from "@/schemas";

export interface IssuesListResponse {
  data: IssueDetail["summary"][];
  meta: IssuesListMeta;
}

export async function listIssues(
  page = 1,
  limit = 20
): Promise<{ data: IssueDetail["summary"][]; meta: IssuesListMeta }> {
  const json = await apiClient
    .get(`api/issues?page=${page}&limit=${limit}`)
    .json();
  return issuesListResponseSchema.parse(json);
}

export async function getIssueDetail(
  owner: string,
  repo: string,
  number: number,
  eventsLimit?: number
): Promise<IssueDetail> {
  let path = `api/issues/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}/${number}`;
  if (eventsLimit !== undefined) {
    path += `?events_limit=${eventsLimit}`;
  }
  const json = await apiClient.get(path).json();
  return issueDetailSchema.parse(json);
}
