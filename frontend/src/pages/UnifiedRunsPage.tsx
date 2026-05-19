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
import { KindBadge } from "@/components/KindBadge";
import { useUnifiedRuns, type UnifiedRunsParams } from "@/hooks";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";

const KIND_VALUES = ["all", "flow", "bot"] as const;
type KindFilter = (typeof KIND_VALUES)[number];

const STATUS_VALUES = ["all", "active", "completed"] as const;
type StatusFilter = (typeof STATUS_VALUES)[number];

function asKind(value: string | null): KindFilter {
  if (value && (KIND_VALUES as readonly string[]).includes(value)) {
    return value as KindFilter;
  }
  return "all";
}

function asStatus(value: string | null): StatusFilter {
  if (value && (STATUS_VALUES as readonly string[]).includes(value)) {
    return value as StatusFilter;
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

export function UnifiedRunsPage() {
  const [params, setParams] = useSearchParams();

  const kind = asKind(params.get("kind"));
  const status = asStatus(params.get("status"));
  const repo = params.get("repo") ?? "";
  const q = params.get("q") ?? "";
  const from = params.get("from") ?? "";
  const to = params.get("to") ?? "";

  const hookParams = useMemo<UnifiedRunsParams>(
    () => ({
      kind: kind === "all" ? undefined : kind,
      status,
      repo: repo || undefined,
      q: q || undefined,
      from: from || undefined,
      to: to || undefined,
    }),
    [kind, status, repo, q, from, to]
  );

  const { data, isLoading, activeError, historyError, isFetching } =
    useUnifiedRuns(hookParams);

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
        <h1 className="text-2xl font-semibold tracking-tight">Runs</h1>
        <span className="text-xs text-muted-foreground">
          自動更新中
          {isFetching ? " · 取得中…" : ""}
        </span>
      </header>

      <div className="grid grid-cols-1 gap-3 rounded-md border bg-card p-4 sm:grid-cols-2 lg:grid-cols-5">
        <Field label="Status">
          <select
            className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
            value={status}
            onChange={(event) =>
              updateParam({
                status: event.target.value === "all" ? "" : event.target.value,
              })
            }
            aria-label="Status"
          >
            <option value="all">All</option>
            <option value="active">Active</option>
            <option value="completed">Completed</option>
          </select>
        </Field>
        <Field label="Kind">
          <select
            className="h-9 w-full rounded-md border border-input bg-transparent px-2 text-sm"
            value={kind}
            onChange={(event) =>
              updateParam({
                kind: event.target.value === "all" ? "" : event.target.value,
              })
            }
            aria-label="Kind"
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
          <div className="flex flex-col gap-2">
            <Input
              type="date"
              value={dateInputFromIso(from)}
              onChange={(event) =>
                updateParam({ from: isoFromDateInput(event.target.value, false) })
              }
            />
            <div className="flex items-center gap-2">
              <span className="text-xs text-muted-foreground">To</span>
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
          </div>
        </Field>
      </div>

      {activeError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load active runs</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {activeError instanceof Error ? activeError.message : "Unknown error"}
            </span>
          </AlertDescription>
        </Alert>
      ) : null}

      {historyError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load history</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {historyError instanceof Error ? historyError.message : "Unknown error"}
            </span>
          </AlertDescription>
        </Alert>
      ) : null}

      {isLoading ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : data.length === 0 && !activeError && !historyError ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          該当する run はありません。
        </p>
      ) : data.length > 0 ? (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-16">Kind</TableHead>
                <TableHead>ID</TableHead>
                <TableHead>Source</TableHead>
                <TableHead className="w-20">Attempt</TableHead>
                <TableHead className="w-24">Status</TableHead>
                <TableHead>Started</TableHead>
                <TableHead>Updated</TableHead>
                <TableHead className="w-24" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {data.map((run) => (
                <TableRow key={run.id}>
                  <TableCell>
                    <KindBadge kind={run.kind} />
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
                  <TableCell>
                    {run.status === "active" ? (
                      <span className="inline-flex items-center rounded-md bg-blue-100 px-2 py-0.5 text-xs font-medium text-blue-800 ring-1 ring-inset ring-blue-600/20">
                        In progress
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
                    title={formatRelativeTime(run.updated_at)}
                  >
                    {run.updated_at ? formatRelativeTime(run.updated_at) : "—"}
                  </TableCell>
                  <TableCell>
                    {run.status === "active" ? (
                      <Link
                        to={`/runs/live/${encodeURIComponent(run.id)}`}
                        className="text-primary underline-offset-2 hover:underline"
                      >
                        Live →
                      </Link>
                    ) : (
                      <Link
                        to={`/runs/history/${encodeURIComponent(run.id)}`}
                        className="text-primary underline-offset-2 hover:underline"
                      >
                        View logs
                      </Link>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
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
