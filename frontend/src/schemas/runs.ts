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
  // attempt is 1-based; 1 for the first run, 2+ for retries (#121).
  // Older daemons do not emit this field; default to 1.
  attempt: z.number().int().min(1).default(1),
});

export type ActiveRun = z.infer<typeof activeRunSchema>;

export const activeRunsResponseSchema = z.object({
  data: z.array(activeRunSchema),
});

export const runInputResponseSchema = z.object({
  data: z.object({
    input: z.string(),
  }),
});

export type RunInputResponse = z.infer<typeof runInputResponseSchema>;

export type ActiveRunsResponse = z.infer<typeof activeRunsResponseSchema>;

export const heartbeatSchema = z.object({
  ts: z.string(),
  elapsed_min: z.number(),
  modified: z.number().default(0),
  tools: z.number().default(0),
  last_tool: z.string().optional().default(""),
  api: z.number().default(0),
  phase: z.string(),
  // RFC3339 when push grace (ci_push_grace) is active; empty otherwise (#89)
  ci_grace: z.string().optional().default(""),
  // RFC3339 when compact grace is active (PreCompact detected); empty otherwise (#127)
  compact_grace: z.string().optional().default(""),
});

export type Heartbeat = z.infer<typeof heartbeatSchema>;

export const heartbeatResponseSchema = z.object({
  data: heartbeatSchema,
});

export type HeartbeatResponse = z.infer<typeof heartbeatResponseSchema>;

// #86 history view: past run logs read from the host filesystem
// without going through metrics.db. `kind` is the same flow/bot label
// the live view uses, so the SPA can share the kind-badge styles.
// #123 item history: past impl + QA runs for a single /runs/:itemId page.
export const itemHistoryEntrySchema = z.object({
  kind: z.enum(["impl", "qa"]),
  run_id: z.string(),
  started_at: z.string().default(""),
  ended_at: z.string().default(""),
  status: z.string().default(""),
  cause: z.string().default(""),
  duration_sec: z.number().default(0),
  attempt: z.number().int().min(1).default(1),
  source: z.string().default(""),
});

export type ItemHistoryEntry = z.infer<typeof itemHistoryEntrySchema>;

export const itemHistoryResponseSchema = z.object({
  data: z.array(itemHistoryEntrySchema),
  meta: z.object({
    impl_count: z.number(),
    qa_count: z.number(),
    truncated: z.boolean().default(false),
  }),
});

export type ItemHistoryResponse = z.infer<typeof itemHistoryResponseSchema>;

export const historyRunSchema = z.object({
  id: z.string(),
  // item_id is the decoded itemID without the _attempt-N suffix (#121).
  // Older daemons do not emit this field; fall back to empty string.
  item_id: z.string().default(""),
  kind: z.string(),
  source: z.string(),
  // attempt is 1-based; 1 for the first run, 2+ for retries (#121).
  attempt: z.number().int().min(1).default(1),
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

// LogEventKind is a string alias that includes known values for documentation
// purposes while remaining forward-compatible with new event types emitted by
// the Claude SDK. Unknown types are passed through as-is rather than mapping
// to "unknown", so new SDK event types show their real name in the UI.
export type LogEventKind = string;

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

function summarizeStreamEvent(record: Record<string, unknown>): string {
  const event = record.event as Record<string, unknown> | undefined;
  if (!event || typeof event !== "object") return "stream_event";
  const eventType = String(event.type ?? "");
  if (eventType === "content_block_delta") {
    const delta = event.delta as Record<string, unknown> | undefined;
    if (!delta) return "content_block_delta";
    const deltaType = String(delta.type ?? "");
    if (deltaType === "text_delta" && typeof delta.text === "string") {
      return `text_delta: ${shortText(delta.text, 80)}`;
    }
    if (deltaType === "input_json_delta" && typeof delta.partial_json === "string") {
      return `tool_input_delta: ${shortText(delta.partial_json, 80)}`;
    }
    if (deltaType === "thinking_delta" && typeof delta.thinking === "string") {
      return `thinking_delta: ${shortText(delta.thinking, 80)}`;
    }
    return deltaType ? `content_block_delta: ${deltaType}` : "content_block_delta";
  }
  return eventType ? `stream_event: ${eventType}` : "stream_event";
}

function summarizeHookEvent(record: Record<string, unknown>): string {
  const hook = typeof record.hook === "string" ? record.hook : "";
  const data =
    typeof record.data === "object" && record.data !== null
      ? (record.data as Record<string, unknown>)
      : {};

  if (hook === "InstructionsLoaded") {
    const filePath = typeof data.file_path === "string" ? data.file_path : "";
    const memType = typeof data.memory_type === "string" ? data.memory_type : "";
    const base = filePath ? (filePath.split("/").pop() ?? filePath) : "";
    return `instructions: ${base}${memType ? ` [${memType}]` : ""}`;
  }
  if (hook === "PreToolUse") {
    const toolName = typeof data.tool_name === "string" ? data.tool_name : "";
    return `pre_tool: ${toolName}`;
  }
  if (hook === "PostToolUse") {
    const toolName = typeof data.tool_name === "string" ? data.tool_name : "";
    return `post_tool: ${toolName}`;
  }
  if (hook === "Stop") {
    const reason = typeof data.stop_reason === "string" ? data.stop_reason : "";
    return `stop${reason ? `: reason=${reason}` : ""}`;
  }
  // Other hooks (SessionStart, Notification, PreCompact, etc.): show hook name
  const eventName =
    typeof data.hook_event_name === "string" ? data.hook_event_name : hook;
  return `hook: ${eventName}`;
}

function summarizeClaudeEvent(record: Record<string, unknown>): string {
  if (typeof record.hook === "string") {
    return summarizeHookEvent(record);
  }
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
          const name = block.name;
          const input = block.input as Record<string, unknown> | undefined;
          if (input && typeof input === "object" && Object.keys(input).length > 0) {
            if (name === "Read" && typeof input.file_path === "string") {
              return `tool_use: Read ${shortText(input.file_path, 120)}`;
            }
            if (name === "Bash" && typeof input.command === "string") {
              return `tool_use: Bash ${shortText(input.command, 120)}`;
            }
            return `tool_use: ${name} ${shortText(JSON.stringify(input), 120)}`;
          }
          return `tool_use: ${name}`;
        }
        if (blockType === "tool_result") {
          const content = block.content;
          if (typeof content === "string") {
            return `tool_result: ${shortText(content, 120)}`;
          }
          if (Array.isArray(content)) {
            for (const c of content) {
              if (typeof c === "object" && c !== null) {
                const cr = c as Record<string, unknown>;
                if (cr.type === "text" && typeof cr.text === "string") {
                  return `tool_result: ${shortText(cr.text, 120)}`;
                }
              }
            }
          }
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
    return summarizeStreamEvent(record);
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
  if (typeof record.hook === "string") return "hook";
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
      // Forward-compatible: return the actual type string so new SDK event
      // types show their real name instead of falling back to "?".
      return type;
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
      const outer = JSON.parse(trimmed) as Record<string, unknown>;

      // SSE envelope format: {"received_at":"...","line":"<raw JSONL>"}
      // The server wraps each line to supply a wall-clock timestamp without
      // modifying the on-disk JSONL schema.
      if (typeof outer.received_at === "string" && typeof outer.line === "string") {
        const receivedAt = outer.received_at;
        const lineStr = outer.line;
        if (lineStr.trim().startsWith("{")) {
          try {
            const parsed = JSON.parse(lineStr) as Record<string, unknown>;
            const kind = kindFromRecord(parsed);
            // Prefer the event's own ts (e.g. heartbeat has one); fall back to received_at.
            const ts = typeof parsed.ts === "string" ? parsed.ts : receivedAt;
            const summary =
              kind === "heartbeat"
                ? summarizeHeartbeat(parsed)
                : summarizeClaudeEvent(parsed);
            return { id, raw: lineStr, kind, ts, summary };
          } catch {
            // Inner line is not valid JSON; treat as plain text with received_at timestamp.
            return {
              id,
              raw: lineStr,
              kind: "text",
              ts: receivedAt,
              summary: shortText(lineStr, 200),
            };
          }
        }
        // Non-JSON inner line.
        return {
          id,
          raw: lineStr,
          kind: "text",
          ts: receivedAt,
          summary: shortText(lineStr, 200),
        };
      }

      // Non-envelope JSON: parse directly (backward compatibility).
      const kind = kindFromRecord(outer);
      const ts = typeof outer.ts === "string" ? outer.ts : undefined;
      const summary =
        kind === "heartbeat" ? summarizeHeartbeat(outer) : summarizeClaudeEvent(outer);
      return { id, raw: trimmed, kind, ts, summary };
    } catch {
      // fall through to text handling
    }
  }
  return { id, raw: trimmed, kind: "text", summary: shortText(trimmed, 200) };
}
