import { useState } from "react";

import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { formatAbsoluteTime } from "@/lib/format";
import { groupConsecutiveEvents } from "@/lib/events";
import type { GroupedEventItem } from "@/lib/events";
import type { IssueEvent } from "@/schemas";

const COL_COUNT = 5;

function IssueEventRow({ ev }: { ev: IssueEvent }) {
  const [expanded, setExpanded] = useState(false);
  const hasBody = Boolean(ev.body);

  return (
    <>
      <TableRow>
        <TableCell className="w-8 px-2">
          {hasBody ? (
            <button
              type="button"
              onClick={() => setExpanded((prev) => !prev)}
              aria-expanded={expanded}
              aria-label={ev.event}
              className="flex h-5 w-5 items-center justify-center rounded text-muted-foreground hover:text-foreground"
            >
              {expanded ? "▼" : "▶"}
            </button>
          ) : null}
        </TableCell>
        <TableCell className="font-mono text-sm">{ev.event}</TableCell>
        <TableCell className="w-32 text-xs text-muted-foreground">
          {ev.actor || "—"}
        </TableCell>
        <TableCell className="w-24 font-mono text-xs text-muted-foreground">
          {ev.comment_id ? `#${ev.comment_id}` : null}
        </TableCell>
        <TableCell className="w-40 text-right text-xs text-muted-foreground">
          {formatAbsoluteTime(ev.at)}
        </TableCell>
      </TableRow>
      {hasBody && expanded && (
        <TableRow>
          <TableCell colSpan={COL_COUNT} className="pb-2 pt-0">
            <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/40 p-2 text-xs">
              {ev.body}
            </pre>
          </TableCell>
        </TableRow>
      )}
    </>
  );
}

function IssueGroupedEventRow({ item }: { item: GroupedEventItem }) {
  const [expanded, setExpanded] = useState(false);
  const { events } = item;
  const newestAt = events[0].at;
  const oldestAt = events[events.length - 1].at;
  const count = events.length;
  const representative = events[0];

  return (
    <>
      <TableRow>
        <TableCell className="w-8 px-2">
          <button
            type="button"
            onClick={() => setExpanded((prev) => !prev)}
            aria-expanded={expanded}
            aria-label={representative.event}
            className="flex h-5 w-5 items-center justify-center rounded text-muted-foreground hover:text-foreground"
          >
            {expanded ? "▼" : "▶"}
          </button>
        </TableCell>
        <TableCell>
          <span className="font-mono text-sm">{representative.event}</span>{" "}
          <span className="text-xs text-muted-foreground">× {count}</span>
        </TableCell>
        <TableCell className="w-32 text-xs text-muted-foreground">
          {representative.actor || "—"}
        </TableCell>
        <TableCell className="w-24 font-mono text-xs text-muted-foreground">
          {representative.comment_id ? `#${representative.comment_id}` : null}
        </TableCell>
        <TableCell className="w-40 text-right text-xs text-muted-foreground">
          {formatAbsoluteTime(oldestAt)} 〜 {formatAbsoluteTime(newestAt)}
        </TableCell>
      </TableRow>
      {expanded &&
        events.map((ev) => (
          <TableRow key={ev.id} className="bg-muted/20">
            <TableCell className="w-8" />
            <TableCell className="font-mono text-xs text-muted-foreground">
              #{ev.id}
            </TableCell>
            <TableCell className="w-32 text-xs text-muted-foreground">
              {ev.actor || "—"}
            </TableCell>
            <TableCell className="w-24 font-mono text-xs text-muted-foreground">
              {ev.comment_id ? `#${ev.comment_id}` : null}
            </TableCell>
            <TableCell className="w-40 text-right text-xs text-muted-foreground">
              {formatAbsoluteTime(ev.at)}
            </TableCell>
          </TableRow>
        ))}
    </>
  );
}

export function IssueEventsTable({ events }: { events: IssueEvent[] }) {
  const grouped = groupConsecutiveEvents(events);

  return (
    <div className="overflow-x-auto rounded-md border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-8" aria-label="toggle" />
            <TableHead>イベント</TableHead>
            <TableHead className="w-32">actor</TableHead>
            <TableHead className="w-24">comment</TableHead>
            <TableHead className="w-40 text-right">時刻</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {grouped.map((item) =>
            item.type === "single" ? (
              <IssueEventRow key={item.event.id} ev={item.event} />
            ) : (
              <IssueGroupedEventRow key={item.events[0].id} item={item} />
            )
          )}
        </TableBody>
      </Table>
    </div>
  );
}
