import { useRef } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { cn } from "@/lib/utils";
import { formatAbsoluteTime } from "@/lib/format";
import type { ParsedLogEvent } from "@/schemas";

interface EventTimelineProps {
  events: ParsedLogEvent[];
  emptyMessage?: string;
}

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
const VIRTUAL_SCROLL_THRESHOLD = 20;
const ROW_HEIGHT = 32;

function EventRow({ event }: { event: ParsedLogEvent }) {
  return (
    <div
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
      <span className="min-w-0 flex-1 truncate text-foreground">{event.summary}</span>
    </div>
  );
}

function VirtualEventTimeline({ events }: { events: ParsedLogEvent[] }) {
  const parentRef = useRef<HTMLDivElement>(null);
  const rowVirtualizer = useVirtualizer({
    count: events.length,
    getScrollElement: () => parentRef.current,
    estimateSize: () => ROW_HEIGHT,
    overscan: 8,
  });

  return (
    <div
      ref={parentRef}
      aria-label="Event timeline"
      data-testid="event-timeline-virtual"
      className="h-[28rem] overflow-y-auto rounded-md border bg-card p-2 font-mono text-xs"
    >
      <div style={{ height: `${rowVirtualizer.getTotalSize()}px`, position: "relative" }}>
        {rowVirtualizer.getVirtualItems().map((virtualRow) => (
          <div
            key={virtualRow.index}
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              width: "100%",
              transform: `translateY(${virtualRow.start}px)`,
            }}
          >
            <EventRow event={events[virtualRow.index]} />
          </div>
        ))}
      </div>
    </div>
  );
}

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

  if (events.length >= VIRTUAL_SCROLL_THRESHOLD) {
    return <VirtualEventTimeline events={events} />;
  }

  return (
    <ol
      aria-label="Event timeline"
      data-testid="event-timeline"
      className="max-h-[28rem] space-y-1 overflow-y-auto rounded-md border bg-card p-2 font-mono text-xs"
    >
      {events.map((event) => (
        <li key={event.id} className="hover:bg-muted/40">
          <EventRow event={event} />
        </li>
      ))}
    </ol>
  );
}
