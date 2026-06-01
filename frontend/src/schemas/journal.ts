import { z } from "zod";

export const journalEntrySchema = z.object({
  ts: z.string(),
  message: z.string(),
  priority: z.number().int(),
  pid: z.string(),
});

export type JournalEntry = z.infer<typeof journalEntrySchema>;

export const crashEventSchema = z.object({
  ts: z.string(),
  kind: z.string(),
  message: z.string(),
  restart_counter: z.number().int(),
});

export type CrashEvent = z.infer<typeof crashEventSchema>;

export const journalSegmentSchema = z.object({
  restart_counter: z.number().int(),
  started_at: z.string(),
  stopped_at: z.string().optional(),
  crash_kinds: z.array(z.string()),
});

export type JournalSegment = z.infer<typeof journalSegmentSchema>;

export const journalWindowEntrySchema = z.object({
  ts: z.string(),
  message: z.string(),
  priority: z.number().int(),
  pid: z.string(),
  is_crash_marker: z.boolean(),
  marker_kind: z.string().optional(),
});

export type JournalWindowEntry = z.infer<typeof journalWindowEntrySchema>;

export const journalCrashesResponseSchema = z.object({
  data: z.array(crashEventSchema),
  warning: z.string().nullable(),
});

export type JournalCrashesResponse = z.infer<typeof journalCrashesResponseSchema>;

export const journalWindowResponseSchema = z.object({
  data: z.array(journalWindowEntrySchema),
  warning: z.string().nullable(),
});

export type JournalWindowResponse = z.infer<typeof journalWindowResponseSchema>;

export const journalSegmentsResponseSchema = z.object({
  data: z.array(journalSegmentSchema),
  warning: z.string().nullable(),
});

export type JournalSegmentsResponse = z.infer<typeof journalSegmentsResponseSchema>;

// Human-readable labels for crash marker kinds.
export const markerKindLabel: Record<string, string> = {
  panic: "panic",
  goroutine_stack: "goroutine stack",
  sigsegv: "SIGSEGV",
  signal_killed: "signal: killed",
  oom: "OOM",
  main_process_exited: "Main process exited",
  start_limit_hit: "start-limit-hit",
};

// Badge color class by marker kind.
export const markerKindColor: Record<string, string> = {
  panic: "bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-300",
  goroutine_stack:
    "bg-orange-100 text-orange-800 dark:bg-orange-900/30 dark:text-orange-300",
  sigsegv: "bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-300",
  signal_killed:
    "bg-yellow-100 text-yellow-800 dark:bg-yellow-900/30 dark:text-yellow-300",
  oom: "bg-purple-100 text-purple-800 dark:bg-purple-900/30 dark:text-purple-300",
  main_process_exited: "bg-blue-100 text-blue-800 dark:bg-blue-900/30 dark:text-blue-300",
  start_limit_hit: "bg-gray-100 text-gray-800 dark:bg-gray-900/30 dark:text-gray-300",
};
