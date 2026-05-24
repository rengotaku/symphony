import { z } from "zod";

export const githubApiCallAggRowSchema = z.object({
  date: z.string(),
  count: z.number().int().nonnegative(),
});

export type GitHubApiCallAggRow = z.infer<typeof githubApiCallAggRowSchema>;

export const githubApiCallsAggregateResponseSchema = z.object({
  data: z.array(githubApiCallAggRowSchema),
  meta: z.object({
    from: z.string(),
    to: z.string(),
  }),
});

export type GitHubApiCallsAggregateResponse = z.infer<
  typeof githubApiCallsAggregateResponseSchema
>;
