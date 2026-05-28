import { z } from "zod";

export const detectionEventRowSchema = z.object({
  id: z.number().int().nonnegative(),
  kind: z.string(),
  thread_key: z.string(),
  external_id: z.string(),
  github_created_at: z.string(),
  detected_at: z.string(),
  started_at: z.string(),
  completed_at: z.string(),
  lag_ms: z.number().int().nonnegative(),
  op: z.string(),
  attrs: z.string(),
  skip_reason: z.string(),
});

export type DetectionEventRow = z.infer<typeof detectionEventRowSchema>;

export const detectionEventsListResponseSchema = z.object({
  data: z.array(detectionEventRowSchema),
  total: z.number().int().nonnegative(),
});

export type DetectionEventsListResponse = z.infer<
  typeof detectionEventsListResponseSchema
>;
