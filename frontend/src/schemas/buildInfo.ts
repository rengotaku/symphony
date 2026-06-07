import { z } from "zod";

export const buildInfoSchema = z.object({
  commit: z.string(),
  built_at: z.string().default(""),
  version: z.string(),
});

export type BuildInfo = z.infer<typeof buildInfoSchema>;
