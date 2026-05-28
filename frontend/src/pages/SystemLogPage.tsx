import { useState } from "react";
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
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { getSysEventsSummary, listSysEvents } from "@/api";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";
import type {
  RateLimitRow,
  SysEventsSummaryResponse,
  SysEventsListResponse,
} from "@/schemas";

const PAGE_LIMIT = 200;
const LEVELS = ["INFO", "WARN", "ERROR"] as const;

function AttrsTooltip({ attrs }: { attrs: string }) {
  if (!attrs || attrs === "{}") return null;
  let entries: [string, unknown][] = [];
  try {
    entries = Object.entries(JSON.parse(attrs));
  } catch {
    return null;
  }
  if (entries.length === 0) return null;
  return (
    <Tooltip delayDuration={0}>
      <TooltipTrigger asChild>
        <span className="ml-1 cursor-default text-muted-foreground underline decoration-dotted">
          ⓘ
        </span>
      </TooltipTrigger>
      <TooltipContent>
        <dl className="space-y-0.5 text-xs">
          {entries.map(([k, v]) => (
            <div key={k} className="flex gap-2">
              <dt className="font-medium">{k}:</dt>
              <dd className="font-mono">{String(v)}</dd>
            </div>
          ))}
        </dl>
      </TooltipContent>
    </Tooltip>
  );
}

function ErrorCell({ error }: { error: string }) {
  if (!error) {
    return <TableCell className="text-xs" />;
  }
  return (
    <TableCell className="max-w-xs text-xs text-destructive">
      <Tooltip delayDuration={0}>
        <TooltipTrigger asChild>
          <span className="block truncate cursor-default">{error}</span>
        </TooltipTrigger>
        <TooltipContent className="max-w-sm break-words">{error}</TooltipContent>
      </Tooltip>
    </TableCell>
  );
}

function formatResetIn(resetAt: string): string {
  if (!resetAt) return "—";
  const diff = new Date(resetAt).getTime() - Date.now();
  if (diff <= 0) return "まもなく";
  const mins = Math.ceil(diff / 60_000);
  return mins >= 60 ? `${Math.floor(mins / 60)}h ${mins % 60}m 後` : `${mins}m 後`;
}

function RateLimitBar({ row }: { row: RateLimitRow }) {
  const pct = row.limit > 0 ? (row.remaining / row.limit) * 100 : 100;
  const isLow = pct < 10;
  return (
    <div className="flex items-center gap-3">
      <span className="w-16 font-mono text-xs">{row.resource}</span>
      <div className="relative h-2 w-32 overflow-hidden rounded-full bg-muted">
        <div
          className={`h-full rounded-full transition-all ${isLow ? "bg-destructive" : "bg-primary"}`}
          style={{ width: `${Math.max(0, Math.min(100, pct))}%` }}
        />
      </div>
      <span
        className={`font-mono text-xs ${isLow ? "font-semibold text-destructive" : ""}`}
      >
        {row.remaining.toLocaleString()} / {row.limit.toLocaleString()}
      </span>
      <span className="text-xs text-muted-foreground">
        ({formatResetIn(row.reset_at)} リセット)
      </span>
    </div>
  );
}

function GitHubAPISummaryCard({
  summary,
  onOpClick,
}: {
  summary: SysEventsSummaryResponse;
  onOpClick: (op: string) => void;
}) {
  return (
    <div className="rounded-lg border bg-card p-4 space-y-4">
      <div className="flex items-center justify-between">
        <h2 className="text-sm font-semibold">GitHub API (直近 {summary.window})</h2>
        {summary.rate_limit.length === 0 && summary.api_calls.length === 0 && (
          <span className="text-xs text-muted-foreground">
            データなし（daemon 起動後に更新されます）
          </span>
        )}
      </div>

      {summary.rate_limit.length > 0 && (
        <div className="space-y-1.5">
          <p className="text-xs text-muted-foreground">Rate Limit</p>
          {summary.rate_limit.map((r) => (
            <RateLimitBar key={r.resource} row={r} />
          ))}
        </div>
      )}

      {summary.api_calls.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs text-muted-foreground">呼び出し件数</p>
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead>
                <tr className="border-b text-left text-muted-foreground">
                  <th className="pb-1 pr-4 font-normal">Op</th>
                  <th className="pb-1 pr-4 text-right font-normal">件数</th>
                  <th className="pb-1 text-right font-normal">エラー</th>
                </tr>
              </thead>
              <tbody>
                {summary.api_calls.map((ac) => (
                  <tr
                    key={ac.op}
                    className="cursor-pointer hover:bg-muted/50"
                    onClick={() => onOpClick(ac.op)}
                    title={`${ac.op} でフィルタ`}
                  >
                    <td className="py-0.5 pr-4 font-mono">{ac.op}</td>
                    <td className="py-0.5 pr-4 text-right">
                      {ac.count.toLocaleString()}
                    </td>
                    <td
                      className={`py-0.5 text-right ${ac.error_count > 0 ? "font-semibold text-destructive" : "text-muted-foreground"}`}
                    >
                      {ac.error_count > 0 ? ac.error_count.toLocaleString() : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  );
}

export function SystemLogPage() {
  const [offset, setOffset] = useState(0);
  const [opFilter, setOpFilter] = useState("");
  const [levelFilter, setLevelFilter] = useState("");

  const summaryQuery = useQuery<SysEventsSummaryResponse>({
    queryKey: ["sys-events-summary"],
    queryFn: () => getSysEventsSummary("1h"),
    refetchInterval: 15_000,
  });

  const query = useQuery<SysEventsListResponse>({
    queryKey: [
      "sys-events",
      { limit: PAGE_LIMIT, offset, op: opFilter, level: levelFilter },
    ],
    queryFn: () =>
      listSysEvents({
        limit: PAGE_LIMIT,
        offset,
        op: opFilter || undefined,
        level: levelFilter || undefined,
      }),
    placeholderData: (previous) => previous,
    refetchInterval: offset === 0 ? 15_000 : false,
  });

  function handleOpClick(op: string) {
    setOpFilter((prev) => (prev === op ? "" : op));
    setOffset(0);
  }

  function handleLevelClick(level: string) {
    setLevelFilter((prev) => (prev === level ? "" : level));
    setOffset(0);
  }

  const paginationControls = query.data && query.data.data.length > 0 && (
    <div className="flex items-center justify-between">
      <p className="text-xs text-muted-foreground">
        全 {query.data.total} 件中 {offset + 1}〜{offset + query.data.data.length}{" "}
        件を表示
      </p>
      <div className="flex items-center gap-2">
        <Button
          size="sm"
          variant="outline"
          disabled={offset === 0}
          onClick={() => setOffset((prev) => Math.max(0, prev - PAGE_LIMIT))}
        >
          Prev
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={offset + query.data.data.length >= query.data.total}
          onClick={() => setOffset((prev) => prev + PAGE_LIMIT)}
        >
          Next
        </Button>
      </div>
    </div>
  );

  return (
    <TooltipProvider>
      <div className="space-y-6">
        <header className="flex items-center justify-between">
          <h1 className="text-2xl font-semibold tracking-tight">System Log</h1>
          <span className="text-xs text-muted-foreground">
            {query.isFetching ? "取得中…" : ""}
          </span>
        </header>

        <p className="text-sm text-muted-foreground">
          デーモンが記録した API 呼び出し・worktree 操作のライフサイクルログ（直近{" "}
          {PAGE_LIMIT} 件）。
        </p>

        {summaryQuery.data && (
          <GitHubAPISummaryCard summary={summaryQuery.data} onOpClick={handleOpClick} />
        )}

        <div className="flex flex-wrap items-center gap-4">
          {opFilter && (
            <div className="flex items-center gap-2">
              <span className="text-xs text-muted-foreground">
                フィルタ中: <code className="font-mono">{opFilter}</code>
              </span>
              <Button
                size="sm"
                variant="ghost"
                className="h-6 px-2 text-xs"
                onClick={() => {
                  setOpFilter("");
                  setOffset(0);
                }}
              >
                クリア
              </Button>
            </div>
          )}

          <div className="flex items-center gap-2">
            <span className="text-xs text-muted-foreground">Level:</span>
            {LEVELS.map((lvl) => (
              <Button
                key={lvl}
                size="sm"
                variant={levelFilter === lvl ? "default" : "outline"}
                className="h-6 px-2 text-xs"
                onClick={() => handleLevelClick(lvl)}
              >
                {lvl}
              </Button>
            ))}
          </div>
        </div>

        {query.isError ? (
          <Alert variant="destructive">
            <AlertTitle>System Log の取得に失敗しました</AlertTitle>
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
        ) : query.data.data.length === 0 ? (
          <p
            className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
            role="status"
          >
            {opFilter || levelFilter
              ? "フィルタ条件に一致するログがありません。"
              : "まだシステムログがありません。"}
          </p>
        ) : (
          <>
            {paginationControls}
            <div className="overflow-x-auto rounded-md border">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-56">時刻</TableHead>
                    <TableHead>Op</TableHead>
                    <TableHead className="w-24">Phase</TableHead>
                    <TableHead className="w-20">Scope</TableHead>
                    <TableHead>対象</TableHead>
                    <TableHead className="w-20 text-right">ms</TableHead>
                    <TableHead className="w-16">Level</TableHead>
                    <TableHead>Error</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {query.data.data.map((row) => (
                    <TableRow
                      key={row.id}
                      className={
                        row.phase === "startup"
                          ? "bg-blue-50 dark:bg-blue-950/20"
                          : row.level === "ERROR"
                            ? "bg-destructive/5"
                            : ""
                      }
                    >
                      <TableCell className="font-mono text-xs">
                        {`${formatAbsoluteTime(row.ts)} (${formatRelativeTime(row.ts)})`}
                      </TableCell>
                      <TableCell className="font-mono text-xs">{row.op}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {row.phase}
                        <AttrsTooltip attrs={row.attrs} />
                      </TableCell>
                      <TableCell className="text-xs">{row.scope}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {row.target_repo
                          ? row.target_number != null
                            ? `${row.target_repo}#${row.target_number}`
                            : row.target_repo
                          : "—"}
                      </TableCell>
                      <TableCell className="text-right text-xs">
                        {row.duration_ms > 0 ? row.duration_ms : "—"}
                      </TableCell>
                      <TableCell>
                        <span
                          className={`text-xs font-medium ${
                            row.level === "ERROR"
                              ? "text-destructive"
                              : "text-muted-foreground"
                          }`}
                        >
                          {row.level}
                        </span>
                      </TableCell>
                      <ErrorCell error={row.error || ""} />
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
            {paginationControls}
          </>
        )}
      </div>
    </TooltipProvider>
  );
}
