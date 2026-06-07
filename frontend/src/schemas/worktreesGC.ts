import { z } from "zod";

export const gcBadgeSchema = z.enum(["safe", "stale", "GC候補", "保護"]);
export type GCBadge = z.infer<typeof gcBadgeSchema>;

export const gcCandidateRowSchema = z.object({
  path: z.string(),
  branch: z.string(),
  thread_key: z.string(),
  badge: gcBadgeSchema,
  reason: z.string(),
});
export type GCCandidateRow = z.infer<typeof gcCandidateRowSchema>;

export const gcCandidatesResponseSchema = z.object({
  data: z.array(gcCandidateRowSchema),
  mode: z.enum(["dry_run", "auto_delete"]),
});
export type GCCandidatesResponse = z.infer<typeof gcCandidatesResponseSchema>;

export const gcHistoryRowSchema = z.object({
  ts: z.string(),
  op: z.string(),
  target_repo: z.string(),
  target_number: z.number().int().positive().optional(),
  attrs: z.string(),
});
export type GCHistoryRow = z.infer<typeof gcHistoryRowSchema>;

export const gcHistoryResponseSchema = z.object({
  data: z.array(gcHistoryRowSchema),
  total: z.number().int().nonnegative(),
});
export type GCHistoryResponse = z.infer<typeof gcHistoryResponseSchema>;

export const gcScanResponseSchema = z.object({
  ok: z.boolean(),
  triggered: z.boolean(),
  message: z.string().optional(),
});
export type GCScanResponse = z.infer<typeof gcScanResponseSchema>;
