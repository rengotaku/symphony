import { Link, useSearchParams } from "react-router-dom";
import { useMemo } from "react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useHistoryRuns } from "@/hooks";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";

// #86 history view. The list is a tabular read-only view of every
// `~/.config/symphony/logs/**/<id>.log` the daemon and bot have ever
// produced. Filters sync to URL query so a deep link is shareable.

const KIND_VALUES = ["all", "flow", "bot"] as const;
type KindFilter = (typeof KIND_VALUES)[number];

function asKind(value: string | null): KindFilter {
  if (value && (KIND_VALUES as readonly string[]).includes(value)) {
    return value as KindFilter;
  }
  return "all";
}

function isoFromDateInput(value: string, end: boolean): string {
  if (!value) return "";
  const suffix = end ? "T23:59:59" : "T00:00:00";
  const local = new Date(`${value}${suffix}`);
  if (Number.isNaN(local.getTime())) return "";
  return local.toISOString();
}

function dateInputFromIso(iso: string): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}

export function HistoryRunsPage() {
  const [params, setParams] = useSearchParams();

  const kind = asKind(params.get("kind"));
  const repo = params.get("repo") ?? "";
  const q = params.get("q") ?? "";
  const from = params.get("from") ?? "";
  const to = params.get("to") ?? "";

  const query = useHistoryRuns(
    useMemo(
      () => ({
        kind,
        repo: repo || undefined,
        q: q || undefined,
        from: from || undefined,
        to: to || undefined,
        limit: 200,
        groupBy: "item",
      }),
      [kind, repo, q, from, to]
    )
  );

  const updateParam = (next: Record<string, string>) => {
    const merged = new URLSearchParams(params);
    for (const [key, value] of Object.entries(next)) {
      if (value) {
        merged.set(key, value);
      } else {
        merged.delete(key);
      }
    }
    setParams(merged, { replace: true });
  };

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Logs</h1>
          <p className="mt-1 text-xs text-muted-foreground">
            flow + bot の全 run ログファイル一覧。flow のメトリクス集計は{" "}
            <a href="/" className="text-primary underline-offset-2 hover:underline">
              History runs
            </a>{" "}
            で参照できます。
          </p>
        </div>
        <span className="text-xs text-muted-foreground">
          30 秒ごとに自動更新
          {query.isFetching ? " · 取得中…" : ""}
        </span>
      </header>

      <div className="grid grid-cols-1 gap-3 rounded-md border bg-card p-4 sm:grid-cols-2 lg:grid-cols-5">
        <Field label="Kind">
          <select
            className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
            value={kind}
            onChange={(event) =>
              updateParam({
                kind: event.target.value === "all" ? "" : event.target.value,
              })
            }
          >
            <option value="all">All</option>
            <option value="flow">impl (flow)</option>
            <option value="bot">QA (bot)</option>
          </select>
        </Field>
        <Field label="Repo (bot)">
          <Input
            type="text"
            placeholder="owner/name"
            value={repo}
            onChange={(event) => updateParam({ repo: event.target.value })}
          />
        </Field>
        <Field label="Search (id/source)">
          <Input
            type="text"
            placeholder="substring"
            value={q}
            onChange={(event) => updateParam({ q: event.target.value })}
          />
        </Field>
        <Field label="From">
          <Input
            type="date"
            value={dateInputFromIso(from)}
            onChange={(event) =>
              updateParam({ from: isoFromDateInput(event.target.value, false) })
            }
          />
        </Field>
        <Field label="To">
          <div className="flex items-end gap-2">
            <Input
              type="date"
              value={dateInputFromIso(to)}
              onChange={(event) =>
                updateParam({ to: isoFromDateInput(event.target.value, true) })
              }
            />
            <button
              type="button"
              onClick={() => setParams(new URLSearchParams(), { replace: true })}
              className="h-9 shrink-0 rounded-md border border-input px-3 text-xs font-medium text-muted-foreground hover:bg-muted"
            >
              Reset
            </button>
          </div>
        </Field>
      </div>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load history</AlertTitle>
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
      ) : query.data.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          該当する run はありません。
        </p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-16">Kind</TableHead>
                <TableHead>ID</TableHead>
                <TableHead>Source</TableHead>
                <TableHead className="w-20">Attempt</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Ended</TableHead>
                <TableHead className="w-24">Size</TableHead>
                <TableHead className="w-24" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {(() => {
                let groupIndex = -1;
                let prevItemID = "";
                return query.data.data.map((run) => {
                  if (run.item_id !== prevItemID) {
                    groupIndex++;
                    prevItemID = run.item_id;
                  }
                  const isOddGroup = groupIndex % 2 !== 0;
                  return (
                    <TableRow
                      key={run.id}
                      className={isOddGroup ? "bg-muted/30" : undefined}
                    >
                      <TableCell>
                        <span
                          className={
                            run.kind === "bot"
                              ? "inline-flex rounded-md border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-amber-700 dark:text-amber-300"
                              : "inline-flex rounded-md border border-sky-500/40 bg-sky-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-sky-700 dark:text-sky-300"
                          }
                          title={
                            run.kind === "bot"
                              ? "@symphony Q&A (bot mention)"
                              : "implementation run (Project v2 dispatch)"
                          }
                        >
                          {run.kind === "bot" ? "QA" : "impl"}
                        </span>
                      </TableCell>
                      <TableCell className="font-mono text-xs">{run.id}</TableCell>
                      <TableCell className="whitespace-nowrap">{run.source}</TableCell>
                      <TableCell>
                        {run.attempt >= 2 ? (
                          <span
                            className="inline-flex rounded-md border border-violet-500/40 bg-violet-500/10 px-2 py-0.5 text-[10px] font-semibold text-violet-700 dark:text-violet-300"
                            aria-label={`attempt ${run.attempt}`}
                          >
                            {run.attempt}
                          </span>
                        ) : null}
                      </TableCell>
                      <TableCell
                        className="whitespace-nowrap"
                        title={formatRelativeTime(run.started_at)}
                      >
                        {run.started_at ? formatAbsoluteTime(run.started_at) : "—"}
                      </TableCell>
                      <TableCell
                        className="whitespace-nowrap"
                        title={formatRelativeTime(run.ended_at)}
                      >
                        {run.ended_at ? formatRelativeTime(run.ended_at) : "—"}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs text-muted-foreground">
                        {formatSize(run.log_size_bytes)}
                      </TableCell>
                      <TableCell>
                        <Link
                          to={`/runs/history/${encodeURIComponent(run.id)}`}
                          className="text-primary underline-offset-2 hover:underline"
                        >
                          View logs
                        </Link>
                      </TableCell>
                    </TableRow>
                  );
                });
              })()}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="flex flex-col gap-1 text-xs font-medium text-muted-foreground">
      <span>{label}</span>
      {children}
    </label>
  );
}
