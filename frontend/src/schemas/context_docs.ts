import { z } from "zod";

export const contextDocFileEntrySchema = z.object({
  name: z.string(),
});

export type ContextDocFileEntry = z.infer<typeof contextDocFileEntrySchema>;

export const contextDocsListSchema = z.object({
  dir: z.string(),
  exists: z.boolean(),
  files: z.array(contextDocFileEntrySchema),
});

export type ContextDocsList = z.infer<typeof contextDocsListSchema>;

export const contextDocFileSchema = z.object({
  name: z.string(),
  content: z.string(),
});

export type ContextDocFile = z.infer<typeof contextDocFileSchema>;
