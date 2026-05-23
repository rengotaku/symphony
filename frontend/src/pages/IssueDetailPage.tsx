import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { listContextDocs } from "@/api/context_docs";
import type { ContextDocsList } from "@/schemas/context_docs";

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
import { KindBadge } from "@/components/KindBadge";
import { StatusBadge } from "@/components/StatusBadge";
import { getIssueDetail } from "@/api";
import {
  formatAbsoluteTime,
  formatDuration,
  formatRelativeTime,
  formatTokens,
} from "@/lib/format";
import { groupConsecutiveEvents } from "@/lib/events";
import type { GroupedEventItem } from "@/lib/events";
import { statusLabel } from "@/lib/status";
import { useItemRunsHistory } from "@/hooks";
import type { IssueDetail, IssueEvent, ItemHistoryEntry } from "@/schemas";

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
          <ContextDocsSection owner={owner} repo={repo} number={number} />
          <PullRequestSection detail={query.data} />
          <WorktreesTable detail={query.data} />
          <PastRunsSection itemId={query.data.summary.item_id} />
          <EventsTimeline detail={query.data} owner={owner} repo={repo} number={number} />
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
        {summary.qa_input_tokens !== undefined && (
          <Field
            label="Q&A"
            value={`${formatTokens(summary.qa_input_tokens)} / ${formatTokens(
              summary.qa_output_tokens ?? 0
            )}`}
          />
        )}
        {summary.impl_input_tokens !== undefined && (
          <Field
            label="impl"
            value={`${formatTokens(summary.impl_input_tokens)} / ${formatTokens(
              summary.impl_output_tokens ?? 0
            )}`}
          />
        )}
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
  // #274: detail.prs is the authoritative list (1:N), populated from
  // bot_issue_prs. Fall back to summary.pr_number for daemons that
  // pre-date the schema migration so the page still renders the single
  // PR they exposed via bot_threads.
  const prs = detail.prs ?? [];
  const fallback =
    prs.length === 0 && detail.summary.pr_number > 0
      ? [
          {
            pr_number: detail.summary.pr_number,
            pr_url: detail.summary.pr_url,
            created_at: "",
          },
        ]
      : [];
  const rows = prs.length > 0 ? prs : fallback;
  return (
    <section className="space-y-2" aria-label="Pull Request">
      <h2 className="text-lg font-medium">
        Pull Request{rows.length > 1 ? `s (${rows.length})` : ""}
      </h2>
      <div className="rounded-md border p-4 text-sm">
        {rows.length === 0 ? (
          <p className="text-muted-foreground">PR 未作成</p>
        ) : (
          <ul className="space-y-2">
            {rows.map((pr) => (
              <li key={pr.pr_number} className="flex items-baseline gap-3">
                <a
                  href={pr.pr_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="font-mono text-primary hover:underline"
                >
                  #{pr.pr_number}
                </a>
                <span className="break-all text-xs text-muted-foreground">
                  {pr.pr_url}
                </span>
                {pr.created_at ? (
                  <span className="ml-auto text-xs text-muted-foreground">
                    {formatRelativeTime(pr.created_at)}
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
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
                <TableHead>Session ID</TableHead>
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
                  <TableCell className="break-all font-mono text-xs">
                    {wt.session_id || "—"}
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

function PastRunsSection({ itemId }: { itemId: string | undefined }) {
  const query = useItemRunsHistory(itemId);
  const total = query.data ? query.data.meta.impl_count + query.data.meta.qa_count : 0;

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">
        Past runs{query.data ? ` (${total})` : ""}
        {query.data?.meta.truncated && (
          <span className="ml-2 text-xs font-normal text-muted-foreground">
            — showing first 100; older runs not displayed
          </span>
        )}
      </h2>
      {!itemId ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          No past runs yet.
        </p>
      ) : query.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : query.isError ? (
        <p className="text-sm text-destructive">Failed to load past runs.</p>
      ) : query.data.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          No past runs yet.
        </p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-16">Kind</TableHead>
                <TableHead>Run ID</TableHead>
                <TableHead>Source</TableHead>
                <TableHead className="w-20">Attempt</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Cause</TableHead>
                <TableHead>Duration</TableHead>
                <TableHead className="w-24" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.data.map((entry) => (
                <PastRunRow key={entry.run_id} entry={entry} />
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </section>
  );
}

function PastRunRow({ entry }: { entry: ItemHistoryEntry }) {
  return (
    <TableRow>
      <TableCell>
        <KindBadge kind={entry.kind} />
      </TableCell>
      <TableCell className="font-mono text-xs">{entry.run_id}</TableCell>
      <TableCell className="whitespace-nowrap">{entry.source || "—"}</TableCell>
      <TableCell>
        {entry.attempt >= 2 ? (
          <span
            className="inline-flex rounded-md border border-violet-500/40 bg-violet-500/10 px-2 py-0.5 text-[10px] font-semibold text-violet-700 dark:text-violet-300"
            aria-label={`attempt ${entry.attempt}`}
          >
            {entry.attempt}
          </span>
        ) : null}
      </TableCell>
      <TableCell
        className="whitespace-nowrap"
        title={formatRelativeTime(entry.started_at)}
      >
        {entry.started_at ? formatAbsoluteTime(entry.started_at) : "—"}
      </TableCell>
      <TableCell>
        {entry.status === "log only" ? (
          <span className="inline-flex rounded-md border border-slate-400/40 bg-slate-400/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-slate-600 dark:text-slate-400">
            log only
          </span>
        ) : (
          <StatusBadge status={entry.status} />
        )}
      </TableCell>
      <TableCell className="text-xs text-muted-foreground">
        {entry.cause || "—"}
      </TableCell>
      <TableCell className="whitespace-nowrap text-xs">
        {entry.duration_sec > 0 ? formatDuration(entry.duration_sec) : "—"}
      </TableCell>
      <TableCell>
        <Link
          to={`/runs/history/${encodeURIComponent(entry.run_id)}`}
          className="text-primary underline-offset-2 hover:underline"
        >
          View logs
        </Link>
      </TableCell>
    </TableRow>
  );
}

function EventsTimeline({
  detail,
  owner,
  repo,
  number,
}: {
  detail: IssueDetail;
  owner: string;
  repo: string;
  number: number;
}) {
  const grouped = groupConsecutiveEvents(detail.events);
  const allEventsPath = `/issues/${owner}/${repo}/${number}/events`;

  return (
    <section className="space-y-2">
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-medium">イベント</h2>
        {detail.meta.events_truncated && (
          <Link
            to={allEventsPath}
            className="text-sm text-primary underline-offset-2 hover:underline"
          >
            全てを表示 →
          </Link>
        )}
      </div>
      {detail.events.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          まだ記録されたイベントはありません。
        </p>
      ) : (
        <>
          <ol className="space-y-3">
            {grouped.map((item) =>
              item.type === "single" ? (
                <EventRow key={item.event.id} ev={item.event} />
              ) : (
                <GroupedEventRow key={item.events[0].id} item={item} />
              )
            )}
          </ol>
          {detail.meta.events_truncated && (
            <p className="text-center text-sm text-muted-foreground">
              上位 {detail.events.length} 件を表示中 —{" "}
              <Link
                to={allEventsPath}
                className="text-primary underline-offset-2 hover:underline"
              >
                全てを表示
              </Link>
            </p>
          )}
        </>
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
  const [expanded, setExpanded] = useState(false);
  const hasBody = Boolean(ev.body);

  const summary = (
    <div className="flex items-baseline gap-3">
      {hasBody && (
        <span aria-hidden="true" className="shrink-0 text-xs">
          {expanded ? "▼" : "▶"}
        </span>
      )}
      <span className="font-mono text-sm">{ev.event}</span>
      <span className="text-xs text-muted-foreground">{ev.actor || "—"}</span>
      {ev.comment_id ? (
        <span className="font-mono text-xs text-muted-foreground">#{ev.comment_id}</span>
      ) : null}
      <span className="ml-auto text-xs text-muted-foreground" title={ev.at}>
        {formatAbsoluteTime(ev.at)}
      </span>
    </div>
  );

  if (!hasBody) {
    return <li className="rounded-md border p-3">{summary}</li>;
  }

  return (
    <li className="rounded-md border">
      <button
        type="button"
        className="w-full rounded-md p-3 text-left hover:bg-muted/40"
        onClick={() => setExpanded((prev) => !prev)}
        aria-expanded={expanded}
      >
        {summary}
      </button>
      {expanded && (
        <pre className="mx-3 mb-3 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/40 p-2 text-xs">
          {ev.body}
        </pre>
      )}
    </li>
  );
}

function ContextDocsSection({
  owner,
  repo,
  number,
}: {
  owner: string;
  repo: string;
  number: number;
}) {
  const contextPath = `/issues/${owner}/${repo}/${number}/context`;

  const query = useQuery<ContextDocsList>({
    queryKey: ["context-docs", owner, repo, number],
    queryFn: () => listContextDocs(owner, repo, number),
  });

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">Context Docs</h2>
      <div className="rounded-md border p-4 text-sm">
        {query.isPending ? (
          <p className="text-muted-foreground">Loading…</p>
        ) : query.isError ? (
          <p className="text-muted-foreground">取得に失敗しました。</p>
        ) : !query.data.exists || query.data.files.length === 0 ? (
          <p className="text-muted-foreground">
            未生成 — <span className="break-all font-mono text-xs">{query.data.dir}</span>
          </p>
        ) : (
          <div className="flex items-center justify-between gap-3">
            <span className="break-all font-mono text-xs text-muted-foreground">
              {query.data.dir}
            </span>
            <Link
              to={contextPath}
              className="shrink-0 text-primary underline-offset-2 hover:underline"
            >
              View files →
            </Link>
          </div>
        )}
      </div>
    </section>
  );
}
