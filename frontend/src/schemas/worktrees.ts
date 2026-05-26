import { z } from "zod";

export const worktreeRowSchema = z.object({
  repo: z.string(),
  owner: z.string().default(""),
  path: z.string(),
  branch: z.string(),
  head: z.string(),
  created_at: z.string().default(""),
  origin: z.string().default(""),
  behind_main: z.number().int().nullable().default(null),
  pr_url: z.string().default(""),
});

export type WorktreeRow = z.infer<typeof worktreeRowSchema>;

export const worktreesResponseSchema = z.object({
  data: z.array(worktreeRowSchema),
});

export const cloneResponseSchema = z.object({
  data: z.object({
    repo: z.string(),
    path: z.string(),
  }),
});

export const addResponseSchema = z.object({
  data: z.object({
    path: z.string(),
    branch: z.string(),
  }),
});

export type CloneResult = z.infer<typeof cloneResponseSchema>["data"];
export type AddResult = z.infer<typeof addResponseSchema>["data"];
