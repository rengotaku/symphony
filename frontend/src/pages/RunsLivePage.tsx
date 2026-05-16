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
import { useActiveRuns } from "@/hooks";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";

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
                <TableHead className="w-24" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.map((run) => (
                <TableRow key={run.run_id}>
                  <TableCell>
                    <span
                      className={
                        run.kind === "bot"
                          ? "inline-flex rounded-md border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-amber-700 dark:text-amber-300"
                          : "inline-flex rounded-md border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-sky-700 dark:text-sky-300"
                      }
                      title={
                        run.kind === "bot"
                          ? "@symphony Q&A run (bot mention)"
                          : "implementation run (Project v2 dispatch)"
                      }
                    >
                      {run.kind === "bot" ? "QA" : "impl"}
                    </span>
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
                    <Link
                      to={`/runs/live/${encodeURIComponent(run.run_id)}`}
                      className="text-primary underline-offset-2 hover:underline"
                    >
                      Live →
                    </Link>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
