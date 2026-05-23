import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { getIssueDetail } from "@/api";
import { formatAbsoluteTime } from "@/lib/format";
import { groupConsecutiveEvents } from "@/lib/events";
import type { GroupedEventItem } from "@/lib/events";
import type { IssueDetail, IssueEvent } from "@/schemas";

const ALL_EVENTS_LIMIT = 500;

export function IssueEventsAllPage() {
  const params = useParams<{ owner: string; repo: string; number: string }>();
  const owner = params.owner ?? "";
  const repo = params.repo ?? "";
  const number = Number(params.number ?? "");

  const enabled = owner !== "" && repo !== "" && Number.isInteger(number) && number > 0;

  const query = useQuery<IssueDetail>({
    queryKey: ["issues", owner, repo, number, "events-all"],
    queryFn: () => getIssueDetail(owner, repo, number, ALL_EVENTS_LIMIT),
    enabled,
  });

  const detailPath = `/issues/${owner}/${repo}/${number}`;

  if (!enabled) {
    return (
      <Alert variant="destructive">
        <AlertTitle>不正な URL</AlertTitle>
        <AlertDescription>owner / repo / number のいずれかが空です。</AlertDescription>
      </Alert>
    );
  }

  return (
    <div className="space-y-6">
      <header className="space-y-2">
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          <Link to="/issues" className="hover:underline">
            ← Issues
          </Link>
          <span>/</span>
          <Link to={detailPath} className="hover:underline">
            {owner}/{repo}#{number}
          </Link>
        </div>
        <h1 className="text-2xl font-semibold tracking-tight">
          全イベント —{" "}
          <span className="font-mono">
            {owner}/{repo}#{number}
          </span>
        </h1>
      </header>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>取得に失敗しました</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {query.error instanceof Error ? query.error.message : "Unknown error"}
            </span>
            <Button size="sm" variant="outline" onClick={() => query.refetch()}>
              Retry
            </Button>
          </AlertDescription>
        </Alert>
      ) : query.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : (
        <AllEventsTimeline detail={query.data} />
      )}
    </div>
  );
}

function AllEventsTimeline({ detail }: { detail: IssueDetail }) {
  const grouped = groupConsecutiveEvents(detail.events);
  const total = detail.events.length;

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">
        イベント{total > 0 ? ` (${total} 件)` : ""}
        {detail.meta.events_truncated && (
          <span className="ml-2 text-xs font-normal text-muted-foreground">
            — 上位 {ALL_EVENTS_LIMIT} 件を表示
          </span>
        )}
      </h2>
      {detail.events.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          まだ記録されたイベントはありません。
        </p>
      ) : (
        <ol className="space-y-3">
          {grouped.map((item) =>
            item.type === "single" ? (
              <EventRow key={item.event.id} ev={item.event} />
            ) : (
              <GroupedEventRow key={item.events[0].id} item={item} />
            )
          )}
        </ol>
      )}
    </section>
  );
}

function GroupedEventRow({ item }: { item: GroupedEventItem }) {
  const [expanded, setExpanded] = useState(false);
  const { events } = item;
  const newestAt = events[0].at;
  const oldestAt = events[events.length - 1].at;
  const count = events.length;
  const representative = events[0];

  return (
    <li className="rounded-md border">
      <button
        type="button"
        className="w-full rounded-md p-3 text-left hover:bg-muted/40"
        onClick={() => setExpanded((prev) => !prev)}
        aria-expanded={expanded}
      >
        <div className="flex items-baseline justify-between gap-3">
          <span className="font-mono text-sm">{representative.event}</span>
          <span className="text-xs text-muted-foreground">× {count}</span>
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
          <span>{representative.actor || "—"}</span>
          <span>
            {formatAbsoluteTime(oldestAt)} 〜 {formatAbsoluteTime(newestAt)}
          </span>
        </div>
      </button>
      {expanded && (
        <ol className="divide-y border-t" aria-label="展開されたイベント一覧">
          {events.map((ev) => (
            <li
              key={ev.id}
              className="flex items-baseline justify-between gap-3 px-3 py-2"
            >
              <span className="font-mono text-xs text-muted-foreground">#{ev.id}</span>
              <span className="text-xs text-muted-foreground" title={ev.at}>
                {formatAbsoluteTime(ev.at)}
              </span>
            </li>
          ))}
        </ol>
      )}
    </li>
  );
}

function EventRow({ ev }: { ev: IssueEvent }) {
  return (
    <li className="rounded-md border p-3">
      <div className="flex items-baseline justify-between gap-3">
        <span className="font-mono text-sm">{ev.event}</span>
        <span className="text-xs text-muted-foreground" title={ev.at}>
          {formatAbsoluteTime(ev.at)}
        </span>
      </div>
      <div className="mt-1 flex items-center gap-3 text-xs text-muted-foreground">
        <span>{ev.actor || "—"}</span>
        {ev.comment_id ? (
          <span className="font-mono">comment #{ev.comment_id}</span>
        ) : null}
      </div>
      {ev.body ? (
        <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/40 p-2 text-xs">
          {ev.body}
        </pre>
      ) : null}
    </li>
  );
}
