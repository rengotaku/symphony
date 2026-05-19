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
