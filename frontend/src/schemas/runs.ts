import { z } from "zod";

export const activeRunSchema = z.object({
  run_id: z.string(),
  item_id: z.string(),
  // Older daemons (pre-#74) do not emit "kind"; treat absent or empty
  // values as "flow" so the legacy coding-run rows keep rendering.
  kind: z
    .string()
    .optional()
    .transform((v) => (v && v.length > 0 ? v : "flow")),
  started_at: z.string(),
  log_file: z.string(),
  log_modified_at: z.string(),
});

export type ActiveRun = z.infer<typeof activeRunSchema>;

export const activeRunsResponseSchema = z.object({
  data: z.array(activeRunSchema),
});

export type ActiveRunsResponse = z.infer<typeof activeRunsResponseSchema>;

export const heartbeatSchema = z.object({
  ts: z.string(),
  elapsed_min: z.number(),
  modified: z.number().default(0),
  tools: z.number().default(0),
  last_tool: z.string().optional().default(""),
  api: z.number().default(0),
  phase: z.string(),
});

export type Heartbeat = z.infer<typeof heartbeatSchema>;

export const heartbeatResponseSchema = z.object({
  data: heartbeatSchema,
});

export type HeartbeatResponse = z.infer<typeof heartbeatResponseSchema>;

// #86 history view: past run logs read from the host filesystem
// without going through metrics.db. `kind` is the same flow/bot label
// the live view uses, so the SPA can share the kind-badge styles.
export const historyRunSchema = z.object({
  id: z.string(),
  kind: z.string(),
  source: z.string(),
  started_at: z.string().default(""),
  ended_at: z.string().default(""),
  log_size_bytes: z.number(),
  has_events: z.boolean().default(false),
});

export type HistoryRun = z.infer<typeof historyRunSchema>;

export const historyRunsResponseSchema = z.object({
  data: z.array(historyRunSchema),
  meta: z
    .object({
      total: z.number(),
      limit: z.number(),
      offset: z.number(),
    })
    .optional(),
});

export type HistoryRunsResponse = z.infer<typeof historyRunsResponseSchema>;

export type LogEventKind =
  | "heartbeat"
  | "assistant"
  | "user"
  | "result"
  | "message_start"
  | "stream_event"
  | "system"
  | "rate_limit"
  | "text"
  | "unknown";

export interface ParsedLogEvent {
  id: string;
  raw: string;
  kind: LogEventKind;
  ts?: string;
  summary: string;
}

function shortText(raw: string, max = 200): string {
  const trimmed = raw.replace(/\s+/g, " ").trim();
  return trimmed.length > max ? trimmed.slice(0, max) + "…" : trimmed;
}

function summarizeHeartbeat(record: Record<string, unknown>): string {
  const phase = typeof record.phase === "string" ? record.phase : "";
  const tools = typeof record.tools === "number" ? record.tools : 0;
  const api = typeof record.api === "number" ? record.api : 0;
  const last = typeof record.last_tool === "string" ? record.last_tool : "";
  const parts = [`phase=${phase}`, `tools=${tools}`, `api=${api}`];
  if (last) parts.push(`last=${last}`);
  return parts.join(" ");
}

function summarizeClaudeEvent(record: Record<string, unknown>): string {
  const type = String(record.type ?? "");
  if (type === "assistant" || type === "user") {
    const message = record.message as Record<string, unknown> | undefined;
    const content = message?.content as Array<Record<string, unknown>> | undefined;
    if (Array.isArray(content)) {
      for (const block of content) {
        const blockType = String(block.type ?? "");
        if (blockType === "text" && typeof block.text === "string") {
          return shortText(block.text, 160);
        }
        if (blockType === "tool_use" && typeof block.name === "string") {
          return `tool_use: ${block.name}`;
        }
        if (blockType === "tool_result") {
          return "tool_result";
        }
        if (blockType === "thinking" && typeof block.thinking === "string") {
          return `thinking: ${shortText(block.thinking, 120)}`;
        }
      }
    }
    return type;
  }
  if (type === "result") {
    const isError = Boolean(record.is_error);
    return `result (${isError ? "error" : "ok"})`;
  }
  if (type === "message_start") {
    return "message_start";
  }
  if (type === "stream_event") {
    return "stream_event";
  }
  if (type === "system") {
    const subtype = typeof record.subtype === "string" ? record.subtype : "";
    return subtype ? `system: ${subtype}` : "system";
  }
  if (type === "rate_limit_event") {
    return "rate_limit_event";
  }
  return type || "unknown";
}

function kindFromRecord(record: Record<string, unknown>): LogEventKind {
  if (record.kind === "heartbeat") return "heartbeat";
  const type = record.type;
  if (typeof type !== "string") return "unknown";
  switch (type) {
    case "assistant":
    case "user":
    case "result":
    case "message_start":
    case "stream_event":
    case "system":
      return type;
    case "rate_limit_event":
      return "rate_limit";
    default:
      return "unknown";
  }
}

let parseSeq = 0;

export function parseLogLine(raw: string): ParsedLogEvent | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  parseSeq += 1;
  const id = `${Date.now()}-${parseSeq}`;
  if (trimmed.startsWith("{")) {
    try {
      const parsed = JSON.parse(trimmed) as Record<string, unknown>;
      const kind = kindFromRecord(parsed);
      const ts = typeof parsed.ts === "string" ? parsed.ts : undefined;
      const summary =
        kind === "heartbeat" ? summarizeHeartbeat(parsed) : summarizeClaudeEvent(parsed);
      return { id, raw: trimmed, kind, ts, summary };
    } catch {
      // fall through to text handling
    }
  }
  return { id, raw: trimmed, kind: "text", summary: shortText(trimmed, 200) };
}
