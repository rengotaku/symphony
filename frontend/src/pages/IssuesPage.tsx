import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { KindBadge } from "@/components/KindBadge";
import { StatusBadge } from "@/components/StatusBadge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { listIssues } from "@/api";
import { formatAbsoluteTime, formatDuration, formatRelativeTime, formatTokens } from "@/lib/format";
import { statusLabel } from "@/lib/status";
import { useItemRunsHistory } from "@/hooks";
import type { IssueSummary, ItemHistoryEntry } from "@/schemas";

const PAGE_LIMIT = 20;
const PAST_RUNS_INLINE_LIMIT = 5;

export function IssuesPage() {
  const [page, setPage] = useState(1);

  const query = useQuery({
    queryKey: ["issues", page],
    queryFn: () => listIssues(page, PAGE_LIMIT),
  });

  const totalPages = query.data
    ? Math.max(1, Math.ceil(query.data.meta.total / PAGE_LIMIT))
    : 1;

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Issues</h1>
        <span className="text-xs text-muted-foreground">
          {query.isFetching ? "取得中…" : ""}
        </span>
      </header>

      <p className="text-sm text-muted-foreground">
        Symphony が観測した issue 単位の履歴。詳細を開くと worktree と
        メンション/レスポンスのタイムラインが見られます。
      </p>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Issues 取得に失敗しました</AlertTitle>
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
      ) : query.data.data.length === 0 && page === 1 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          まだ Symphony が反応した issue がありません。
        </p>
      ) : (
        <>
          <IssuesTable rows={query.data.data} />
          <Pagination
            page={page}
            totalPages={totalPages}
            total={query.data.meta.total}
            onPageChange={setPage}
          />
        </>
      )}
    </div>
  );
}

function IssuesTable({ rows }: { rows: IssueSummary[] }) {
  const [expandedKey, setExpandedKey] = useState<string | null>(null);

  return (
    <div className="overflow-x-auto rounded-md border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-8" aria-label="expand" />
            <TableHead className="w-72">Issue</TableHead>
            <TableHead className="w-32">Status</TableHead>
            <TableHead className="w-24">PR</TableHead>
            <TableHead>最終アクション</TableHead>
            <TableHead className="w-32 text-right">入力 tokens</TableHead>
            <TableHead className="w-32 text-right">出力 tokens</TableHead>
            <TableHead className="w-20" aria-label="actions" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => (
            <IssueRow
              key={row.thread_key}
              row={row}
              expanded={expandedKey === row.thread_key}
              onToggle={() =>
                setExpandedKey((prev) =>
                  prev === row.thread_key ? null : row.thread_key
                )
              }
            />
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

function IssueRow({
  row,
  expanded,
  onToggle,
}: {
  row: IssueSummary;
  expanded: boolean;
  onToggle: () => void;
}) {
  const issueURL = `https://github.com/${row.owner}/${row.repo}/issues/${row.number}`;

  return (
    <>
      <TableRow className={expanded ? "bg-muted/30" : undefined}>
        <TableCell className="px-2">
          <button
            type="button"
            onClick={onToggle}
            aria-expanded={expanded}
            aria-label={expanded ? "折りたたむ" : "Past runs を展開"}
            className="flex h-5 w-5 items-center justify-center rounded text-muted-foreground hover:text-foreground"
          >
            {expanded ? "▲" : "▼"}
          </button>
        </TableCell>
        <TableCell className="font-mono text-xs">
          <a
            href={issueURL}
            target="_blank"
            rel="noopener noreferrer"
            className="text-primary hover:underline"
          >
            {row.owner}/{row.repo}#{row.number}
          </a>
        </TableCell>
        <TableCell>
          <span className="text-xs">
            {statusLabel(row.last_seen_status) || "—"}
          </span>
        </TableCell>
        <TableCell className="text-xs">
          {row.pr_number > 0 ? (
            <a
              href={row.pr_url}
              target="_blank"
              rel="noopener noreferrer"
              className="font-mono text-primary hover:underline"
            >
              #{row.pr_number}
            </a>
          ) : (
            <span className="text-muted-foreground">—</span>
          )}
        </TableCell>
        <TableCell className="text-xs">
          <div>
            {row.last_action_at ? formatAbsoluteTime(row.last_action_at) : "—"}
          </div>
          {row.last_action_at ? (
            <div className="text-muted-foreground">
              {formatRelativeTime(row.last_action_at)}
            </div>
          ) : null}
        </TableCell>
        <TableCell className="text-right text-xs">
          {formatTokens(row.total_input_tokens)}
        </TableCell>
        <TableCell className="text-right text-xs">
          {formatTokens(row.total_output_tokens)}
        </TableCell>
        <TableCell>
          <Button asChild size="sm" variant="outline">
            <Link to={`/issues/${row.owner}/${row.repo}/${row.number}`}>
              詳細
            </Link>
          </Button>
        </TableCell>
      </TableRow>
      {expanded && (
        <TableRow>
          <TableCell colSpan={8} className="bg-muted/20 p-0">
            <InlinePastRuns row={row} />
          </TableCell>
        </TableRow>
      )}
    </>
  );
}

function InlinePastRuns({ row }: { row: IssueSummary }) {
  const query = useItemRunsHistory(row.item_id);

  if (!row.item_id) {
    return (
      <p className="p-4 text-sm text-muted-foreground">
        Past runs なし（impl 実行記録がありません）
      </p>
    );
  }
  if (query.isPending) {
    return (
      <p className="p-4 text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }
  if (query.isError) {
    return (
      <p className="p-4 text-sm text-destructive">Past runs の取得に失敗しました。</p>
    );
  }

  const entries = query.data.data.slice(0, PAST_RUNS_INLINE_LIMIT);
  const detailPath = `/issues/${row.owner}/${row.repo}/${row.number}`;

  return (
    <div className="px-4 py-3">
      <div className="mb-2 flex items-center justify-between">
        <span className="text-xs font-medium text-muted-foreground">
          Past runs (上位 {PAST_RUNS_INLINE_LIMIT} 件)
        </span>
        <Link
          to={detailPath}
          className="text-xs text-primary underline-offset-2 hover:underline"
        >
          全件を見る →
        </Link>
      </div>
      {entries.length === 0 ? (
        <p className="text-xs text-muted-foreground">記録なし</p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-16">Kind</TableHead>
                <TableHead>Run ID</TableHead>
                <TableHead>Source</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Duration</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {entries.map((entry) => (
                <InlinePastRunRow key={entry.run_id} entry={entry} />
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}

function InlinePastRunRow({ entry }: { entry: ItemHistoryEntry }) {
  return (
    <TableRow>
      <TableCell>
        <KindBadge kind={entry.kind} />
      </TableCell>
      <TableCell className="font-mono text-xs">{entry.run_id}</TableCell>
      <TableCell className="whitespace-nowrap text-xs">{entry.source || "—"}</TableCell>
      <TableCell
        className="whitespace-nowrap text-xs"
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
      <TableCell className="whitespace-nowrap text-xs">
        {entry.duration_sec > 0 ? formatDuration(entry.duration_sec) : "—"}
      </TableCell>
    </TableRow>
  );
}

function Pagination({
  page,
  totalPages,
  total,
  onPageChange,
}: {
  page: number;
  totalPages: number;
  total: number;
  onPageChange: (p: number) => void;
}) {
  if (totalPages <= 1) return null;

  return (
    <div className="flex items-center justify-between text-sm">
      <span className="text-muted-foreground">
        全 {total} 件 / ページ {page} / {totalPages}
      </span>
      <div className="flex gap-2">
        <Button
          size="sm"
          variant="outline"
          disabled={page <= 1}
          onClick={() => onPageChange(page - 1)}
        >
          Prev
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          Next
        </Button>
      </div>
    </div>
  );
}
