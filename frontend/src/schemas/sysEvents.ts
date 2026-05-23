import { z } from "zod";

export const sysEventRowSchema = z.object({
  id: z.number().int().nonnegative(),
  ts: z.string(),
  op: z.string(),
  phase: z.string(),
  op_id: z.string(),
  scope: z.string(),
  target_repo: z.string(),
  target_number: z.number().int().positive().optional(),
  duration_ms: z.number().int().nonnegative(),
  level: z.string(),
  error: z.string().optional().default(""),
  attrs: z.string(),
});

export type SysEventRow = z.infer<typeof sysEventRowSchema>;

export const sysEventsListResponseSchema = z.object({
  data: z.array(sysEventRowSchema),
  total: z.number().int().nonnegative(),
});

export type SysEventsListResponse = z.infer<typeof sysEventsListResponseSchema>;

export const rateLimitRowSchema = z.object({
  resource: z.string(),
  limit: z.number().int().nonnegative(),
  remaining: z.number().int().nonnegative(),
  reset_at: z.string(),
  observed_at: z.string(),
});

export type RateLimitRow = z.infer<typeof rateLimitRowSchema>;

export const apiCallStatRowSchema = z.object({
  op: z.string(),
  count: z.number().int().nonnegative(),
  error_count: z.number().int().nonnegative(),
});

export type APICallStatRow = z.infer<typeof apiCallStatRowSchema>;

export const sysEventsSummaryResponseSchema = z.object({
  window: z.string(),
  rate_limit: z.array(rateLimitRowSchema),
  api_calls: z.array(apiCallStatRowSchema),
});

export type SysEventsSummaryResponse = z.infer<
  typeof sysEventsSummaryResponseSchema
>;
