import { cn } from "@/lib/utils";
import { formatAbsoluteTime } from "@/lib/format";
import type { ParsedLogEvent } from "@/schemas";

interface EventTimelineProps {
  events: ParsedLogEvent[];
  emptyMessage?: string;
}

// Known-kind label overrides. Unknown kinds fall back to the kind string itself.
const KIND_LABEL: Partial<Record<string, string>> = {
  heartbeat: "heartbeat",
  assistant: "assistant",
  user: "user",
  result: "result",
  message_start: "msg_start",
  stream_event: "stream",
  system: "system",
  rate_limit: "rate_limit",
  text: "text",
  hook: "hook",
};

// Known-kind CSS classes. Unknown kinds fall back to the default gray style.
const KIND_CLASS: Partial<Record<string, string>> = {
  heartbeat: "bg-amber-100 text-amber-800 ring-amber-600/20",
  assistant: "bg-indigo-100 text-indigo-800 ring-indigo-600/20",
  user: "bg-sky-100 text-sky-800 ring-sky-600/20",
  result: "bg-green-100 text-green-800 ring-green-600/20",
  message_start: "bg-gray-100 text-gray-700 ring-gray-500/20",
  stream_event: "bg-gray-100 text-gray-700 ring-gray-500/20",
  system: "bg-purple-100 text-purple-800 ring-purple-600/20",
  rate_limit: "bg-red-100 text-red-800 ring-red-600/20",
  text: "bg-gray-100 text-gray-700 ring-gray-500/20",
  hook: "bg-violet-100 text-violet-800 ring-violet-600/20",
};

const DEFAULT_KIND_CLASS = "bg-gray-100 text-gray-600 ring-gray-500/20";

export function EventTimeline({
  events,
  emptyMessage = "イベント未受信",
}: EventTimelineProps) {
  if (events.length === 0) {
    return (
      <div
        role="status"
        className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
      >
        {emptyMessage}
      </div>
    );
  }
  return (
    <ol
      aria-label="Event timeline"
      data-testid="event-timeline"
      className="max-h-[28rem] space-y-1 overflow-y-auto rounded-md border bg-card p-2 font-mono text-xs"
    >
      {events.map((event) => (
        <li
          key={event.id}
          className="flex items-start gap-2 rounded-sm px-2 py-1 hover:bg-muted/40"
          data-kind={event.kind}
        >
          <span className="shrink-0 text-muted-foreground tabular-nums">
            {event.ts ? formatAbsoluteTime(event.ts) : "—"}
          </span>
          <span
            className={cn(
              "shrink-0 rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase ring-1 ring-inset",
              KIND_CLASS[event.kind] ?? DEFAULT_KIND_CLASS
            )}
          >
            {KIND_LABEL[event.kind] ?? event.kind}
          </span>
          <span className="min-w-0 flex-1 break-words text-foreground">
            {event.summary}
          </span>
        </li>
      ))}
    </ol>
  );
}
