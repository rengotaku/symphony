import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { getIssueDetail } from "@/api";
import { formatAbsoluteTime, formatRelativeTime, formatTokens } from "@/lib/format";
import { groupConsecutiveEvents } from "@/lib/events";
import type { GroupedEventItem } from "@/lib/events";
import { statusLabel } from "@/lib/status";
import type { IssueDetail, IssueEvent } from "@/schemas";

export function IssueDetailPage() {
  const params = useParams<{ owner: string; repo: string; number: string }>();
  const owner = params.owner ?? "";
  const repo = params.repo ?? "";
  const number = Number(params.number ?? "");

  const enabled = owner !== "" && repo !== "" && Number.isInteger(number) && number > 0;

  const query = useQuery<IssueDetail>({
    queryKey: ["issues", owner, repo, number],
    queryFn: () => getIssueDetail(owner, repo, number),
    enabled,
  });

  if (!enabled) {
    return (
      <Alert variant="destructive">
        <AlertTitle>不正な URL</AlertTitle>
        <AlertDescription>owner / repo / number のいずれかが空です。</AlertDescription>
      </Alert>
    );
  }

  const issueURL = `https://github.com/${owner}/${repo}/issues/${number}`;

  return (
    <div className="space-y-8">
      <header className="space-y-2">
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          <Link to="/issues" className="hover:underline">
            ← Issues
          </Link>
        </div>
        <h1 className="text-2xl font-semibold tracking-tight">
          <span className="font-mono">
            {owner}/{repo}#{number}
          </span>
        </h1>
        <a
          href={issueURL}
          target="_blank"
          rel="noopener noreferrer"
          className="text-sm text-primary hover:underline"
        >
          {issueURL}
        </a>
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
        <>
          <SummaryCard detail={query.data} />
          <PullRequestSection detail={query.data} />
          <WorktreesTable detail={query.data} />
          <EventsTimeline detail={query.data} />
        </>
      )}
    </div>
  );
}

function SummaryCard({ detail }: { detail: IssueDetail }) {
  const { summary } = detail;
  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">概要</h2>
      <div className="grid grid-cols-1 gap-2 rounded-md border p-4 text-sm sm:grid-cols-2">
        <Field label="Status" value={statusLabel(summary.last_seen_status) || "—"} />
        <Field label="Session ID" value={summary.session_id || "—"} mono />
        <Field
          label="入力 / 出力 tokens"
          value={`${formatTokens(summary.total_input_tokens)} / ${formatTokens(
            summary.total_output_tokens
          )}`}
        />
        <Field
          label="最終レスポンス"
          value={
            summary.last_response_at
              ? `${formatAbsoluteTime(summary.last_response_at)} (${formatRelativeTime(
                  summary.last_response_at
                )})`
              : "—"
          }
        />
        <Field
          label="更新"
          value={
            summary.updated_at
              ? `${formatAbsoluteTime(summary.updated_at)} (${formatRelativeTime(
                  summary.updated_at
                )})`
              : "—"
          }
        />
      </div>
    </section>
  );
}

function Field({
  label,
  value,
  mono,
  breakAll,
}: {
  label: string;
  value: string;
  mono?: boolean;
  breakAll?: boolean;
}) {
  return (
    <div className="space-y-0.5">
      <div className="text-xs text-muted-foreground">{label}</div>
      <div
        className={["text-sm", mono ? "font-mono" : "", breakAll ? "break-all" : ""]
          .join(" ")
          .trim()}
      >
        {value}
      </div>
    </div>
  );
}

function PullRequestSection({ detail }: { detail: IssueDetail }) {
  const { pr_number, pr_url } = detail.summary;
  return (
    <section className="space-y-2" aria-label="Pull Request">
      <h2 className="text-lg font-medium">Pull Request</h2>
      <div className="rounded-md border p-4 text-sm">
        {pr_number > 0 ? (
          <a
            href={pr_url}
            target="_blank"
            rel="noopener noreferrer"
            className="font-mono text-primary hover:underline"
          >
            #{pr_number} — {pr_url}
          </a>
        ) : (
          <p className="text-muted-foreground">PR 未作成</p>
        )}
      </div>
    </section>
  );
}

function WorktreesTable({ detail }: { detail: IssueDetail }) {
  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">Worktrees</h2>
      {detail.worktrees.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          この issue 用の worktree はありません。
        </p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Branch</TableHead>
                <TableHead>Path</TableHead>
                <TableHead className="w-24">Head</TableHead>
                <TableHead className="w-44">作成日</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {detail.worktrees.map((wt) => (
                <TableRow key={wt.path}>
                  <TableCell className="font-mono text-xs">{wt.branch}</TableCell>
                  <TableCell className="break-all font-mono text-xs">{wt.path}</TableCell>
                  <TableCell className="font-mono text-xs">
                    {wt.head ? wt.head.slice(0, 7) : "—"}
                  </TableCell>
                  <TableCell className="text-xs">
                    <div>{formatAbsoluteTime(wt.created_at)}</div>
                    {wt.created_at ? (
                      <div className="text-muted-foreground">
                        {formatRelativeTime(wt.created_at)}
                      </div>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </section>
  );
}

function EventsTimeline({ detail }: { detail: IssueDetail }) {
  const grouped = groupConsecutiveEvents(detail.events);
  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">イベント</h2>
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
  // events are ordered newest-first (desc by at)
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
