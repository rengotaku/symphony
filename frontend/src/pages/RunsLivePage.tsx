import { useState } from "react";
import { Link } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { KindBadge } from "@/components/KindBadge";
import { useActiveRuns, useRunInput } from "@/hooks";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";
import type { ActiveRun } from "@/schemas";

function RunInputPanel({ runId, onClose }: { runId: string; onClose: () => void }) {
  const query = useRunInput(runId, true);

  let content: React.ReactNode;
  if (query.isPending) {
    content = (
      <span className="text-xs text-muted-foreground" role="status">
        Loading…
      </span>
    );
  } else if (query.isError || query.data == null) {
    content = (
      <span className="text-xs text-muted-foreground">
        No input recorded for this run.
      </span>
    );
  } else {
    content = (
      <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded bg-muted/50 p-3 text-xs font-mono">
        {query.data}
      </pre>
    );
  }

  return (
    <TableRow>
      <TableCell colSpan={6} className="bg-muted/30 py-3">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0 flex-1">{content}</div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close input panel"
            className="shrink-0 rounded p-0.5 text-muted-foreground hover:text-foreground"
          >
            ✕
          </button>
        </div>
      </TableCell>
    </TableRow>
  );
}

function RunRow({ run }: { run: ActiveRun }) {
  const [open, setOpen] = useState(false);

  return (
    <>
      <TableRow key={run.run_id}>
        <TableCell>
          <KindBadge kind={run.kind} />
        </TableCell>
        <TableCell className="font-mono text-xs">
          {run.run_id}
          {run.attempt >= 2 ? (
            <span
              className="ml-1 inline-flex rounded-md border border-violet-500/40 bg-violet-500/10 px-1 py-0.5 text-[10px] font-semibold text-violet-700 dark:text-violet-300"
              aria-label={`attempt ${run.attempt}`}
            >
              attempt {run.attempt}
            </span>
          ) : null}
        </TableCell>
        <TableCell className="whitespace-nowrap">{run.item_id}</TableCell>
        <TableCell
          className="whitespace-nowrap"
          title={formatRelativeTime(run.started_at)}
        >
          {run.started_at ? formatAbsoluteTime(run.started_at) : "—"}
        </TableCell>
        <TableCell
          className="whitespace-nowrap"
          title={formatRelativeTime(run.log_modified_at)}
        >
          {formatRelativeTime(run.log_modified_at)}
        </TableCell>
        <TableCell>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => setOpen((v) => !v)}
              className="text-xs text-muted-foreground underline-offset-2 hover:text-foreground hover:underline"
              aria-expanded={open}
            >
              Input {open ? "▲" : "▼"}
            </button>
            <Link
              to={`/runs/live/${encodeURIComponent(run.run_id)}`}
              className="text-primary underline-offset-2 hover:underline"
            >
              Live →
            </Link>
          </div>
        </TableCell>
      </TableRow>
      {open ? <RunInputPanel runId={run.run_id} onClose={() => setOpen(false)} /> : null}
    </>
  );
}

export function RunsLivePage() {
  const query = useActiveRuns();

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Active runs</h1>
        <span className="text-xs text-muted-foreground">
          5 秒ごとに自動更新
          {query.isFetching ? " · 取得中…" : ""}
        </span>
      </header>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load active runs</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {query.error instanceof Error ? query.error.message : "Unknown error"}
            </span>
            <button
              type="button"
              onClick={() => query.refetch()}
              className="rounded-md border border-current px-3 py-1 text-xs font-medium hover:bg-destructive/10"
            >
              Retry
            </button>
          </AlertDescription>
        </Alert>
      ) : query.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : query.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          現在 active な run はありません。
        </p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-16">Kind</TableHead>
                <TableHead>Run ID</TableHead>
                <TableHead>Item</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Last log</TableHead>
                <TableHead className="w-32" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.map((run) => (
                <RunRow key={run.run_id} run={run} />
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
