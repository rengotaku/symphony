import { z } from "zod";

export const issueSummarySchema = z.object({
  thread_key: z.string(),
  owner: z.string(),
  repo: z.string(),
  number: z.number().int().nonnegative(),
  last_seen_status: z.string(),
  last_response_at: z.string(),
  updated_at: z.string(),
  session_id: z.string(),
  total_input_tokens: z.number().int().nonnegative(),
  total_output_tokens: z.number().int().nonnegative(),
  // Breakdown fields (#180): optional for backward-compat with older frontends.
  qa_input_tokens: z.number().int().nonnegative().optional(),
  qa_output_tokens: z.number().int().nonnegative().optional(),
  impl_input_tokens: z.number().int().nonnegative().optional(),
  impl_output_tokens: z.number().int().nonnegative().optional(),
  last_action_at: z.string().optional(),
  item_id: z.string().optional(),
  pr_number: z.number().int().nonnegative(),
  pr_url: z.string(),
});

export type IssueSummary = z.infer<typeof issueSummarySchema>;

export const issuesListMetaSchema = z.object({
  total: z.number().int().nonnegative(),
  page: z.number().int().positive(),
  limit: z.number().int().positive(),
});

export type IssuesListMeta = z.infer<typeof issuesListMetaSchema>;

export const issuesListResponseSchema = z.object({
  data: z.array(issueSummarySchema),
  meta: issuesListMetaSchema,
});

export const issueWorktreeRowSchema = z.object({
  path: z.string(),
  branch: z.string(),
  head: z.string(),
  session_id: z.string(),
  created_at: z.string(),
});

export type IssueWorktreeRow = z.infer<typeof issueWorktreeRowSchema>;

export const issueEventSchema = z.object({
  id: z.number().int().nonnegative(),
  event: z.string(),
  actor: z.string(),
  comment_id: z.number().int().nonnegative(),
  body: z.string(),
  at: z.string(),
});

export type IssueEvent = z.infer<typeof issueEventSchema>;

// IssuePR is one row of bot_issue_prs (#274). The detail page lists 0–N
// of these so a single issue can surface every PR symphony has linked to
// it (re-runs after a rejected PR, follow-up fixes, etc.). prs is optional
// on the wire for forward-compat with older daemons that haven't shipped
// the schema migration yet.
export const issuePRSchema = z.object({
  pr_number: z.number().int().nonnegative(),
  pr_url: z.string(),
  created_at: z.string(),
});

export type IssuePR = z.infer<typeof issuePRSchema>;

export const issueDetailMetaSchema = z.object({
  events_truncated: z.boolean(),
});

export const issueDetailSchema = z.object({
  summary: issueSummarySchema,
  prs: z.array(issuePRSchema).optional().default([]),
  worktrees: z.array(issueWorktreeRowSchema),
  events: z.array(issueEventSchema),
  meta: issueDetailMetaSchema,
});

export type IssueDetail = z.infer<typeof issueDetailSchema>;
