import { z } from "zod";

export const schemaFieldSchema = z.object({
  type: z.string(),
  default: z.unknown().optional(),
  required: z.boolean().default(false),
  env_var: z.string().default(""),
  description: z.string().default(""),
});
export type SchemaField = z.infer<typeof schemaFieldSchema>;

export const configSchemaResponseSchema = z.record(z.string(), schemaFieldSchema);
export type ConfigSchemaResponse = z.infer<typeof configSchemaResponseSchema>;

export const projectEntrySchema = z.object({
  project_url: z.string(),
  board_issue_url: z.string().optional().default(""),
  repos: z.array(z.string()).optional().default([]),
  project_id: z.string().optional().default(""),
  status_field_id: z.string().optional().default(""),
});
export type ProjectEntry = z.infer<typeof projectEntrySchema>;

export const configValuesSchema = z.record(z.string(), z.unknown());
export type ConfigValues = z.infer<typeof configValuesSchema>;

export const configStatusSchema = z.object({
  last_rollback_at: z.string().default(""),
  has_backup: z.boolean().default(false),
  pending: z.boolean().default(false),
});
export type ConfigStatus = z.infer<typeof configStatusSchema>;

export const addProjectResponseSchema = z.object({
  status: z.string(),
  project: z.object({
    project_url: z.string(),
    project_id: z.string(),
    status_field_id: z.string(),
  }),
});
export type AddProjectResponse = z.infer<typeof addProjectResponseSchema>;
