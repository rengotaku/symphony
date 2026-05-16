import { z } from "zod";

export const metricRowSchema = z.object({
  item_id: z.string(),
  issue_url: z.string(),
  repo: z.string(),
  issue_kind: z.string(),
  model: z.string(),
  input_tokens: z.number(),
  output_tokens: z.number(),
  cache_read: z.number(),
  cache_write: z.number(),
  duration_sec: z.number(),
  exit_code: z.number(),
  status: z.string(),
  started_at: z.string(),
  finished_at: z.string(),
  worktree_path: z.string().default(""),
});

export type MetricRow = z.infer<typeof metricRowSchema>;

export const metricsListResponseSchema = z.object({
  data: z.array(metricRowSchema),
  meta: z.object({
    total: z.number(),
    limit: z.number(),
    offset: z.number(),
  }),
});

export type MetricsListResponse = z.infer<typeof metricsListResponseSchema>;

export const metricDetailSchema = metricRowSchema.extend({
  log_file: z.string().nullable(),
});

export type MetricDetail = z.infer<typeof metricDetailSchema>;

export const metricDetailResponseSchema = z.object({
  data: metricDetailSchema,
});

export type MetricDetailResponse = z.infer<typeof metricDetailResponseSchema>;

export const aggRowSchema = z.object({
  key: z.string(),
  runs: z.number(),
  input_tokens: z.number(),
  output_tokens: z.number(),
  cache_read: z.number(),
  cache_write: z.number(),
});

export type AggRow = z.infer<typeof aggRowSchema>;

export const aggregateGroupBySchema = z.enum(["day", "model", "repo"]);
export type AggregateGroupBy = z.infer<typeof aggregateGroupBySchema>;

export const aggregateResponseSchema = z.object({
  data: z.array(aggRowSchema),
  meta: z.object({
    groupBy: aggregateGroupBySchema,
    from: z.string(),
    to: z.string(),
  }),
});

export type AggregateResponse = z.infer<typeof aggregateResponseSchema>;
