import { z } from "zod";

import { rateLimitRowSchema } from "./sysEvents";

export const githubApiCallAggRowSchema = z.object({
  date: z.string(),
  op: z.string(),
  count: z.number().int().nonnegative(),
  error_count: z.number().int().nonnegative(),
});

export type GitHubApiCallAggRow = z.infer<typeof githubApiCallAggRowSchema>;

export const githubApiCallsAggregateResponseSchema = z.object({
  data: z.array(githubApiCallAggRowSchema),
  meta: z.object({
    from: z.string(),
    to: z.string(),
  }),
  rate_limit: z.array(rateLimitRowSchema),
});

export type GitHubApiCallsAggregateResponse = z.infer<
  typeof githubApiCallsAggregateResponseSchema
>;
