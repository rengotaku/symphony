import { z } from "zod";

export const docsTreeFileSchema = z.object({
  type: z.literal("file"),
  name: z.string(),
  path: z.string(),
});

export type DocsTreeFile = z.infer<typeof docsTreeFileSchema>;

export type DocsTreeFolder = {
  type: "folder";
  name: string;
  path: string;
  children: DocsTreeNode[];
};

export type DocsTreeNode = DocsTreeFile | DocsTreeFolder;

export const docsTreeNodeSchema: z.ZodType<DocsTreeNode> = z.lazy(() =>
  z.union([
    docsTreeFileSchema,
    z.object({
      type: z.literal("folder"),
      name: z.string(),
      path: z.string(),
      children: z.array(docsTreeNodeSchema),
    }),
  ])
);

export const docsTreeSchema = z.object({
  nodes: z.array(docsTreeNodeSchema),
});

export type DocsTree = z.infer<typeof docsTreeSchema>;

export const docFileSchema = z.object({
  path: z.string(),
  content: z.string(),
});

export type DocFile = z.infer<typeof docFileSchema>;
