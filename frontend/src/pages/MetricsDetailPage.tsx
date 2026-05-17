import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { ArrowLeft, Copy, Check } from "lucide-react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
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
import {
  formatAbsoluteTime,
  formatDuration,
  formatRelativeTime,
  formatTokens,
} from "@/lib/format";
import { useMetric, useItemRunsHistory } from "@/hooks";
import type { MetricDetail, ItemHistoryEntry } from "@/schemas";

export function MetricsDetailPage() {
  const { itemId } = useParams<{ itemId: string }>();
  const query = useMetric(itemId);

  return (
    <div className="space-y-6">
      <header className="flex items-center gap-3">
        <Button asChild variant="ghost" size="sm">
          <Link to="/">
            <ArrowLeft className="size-4" />
            Back
          </Link>
        </Button>
        <h1 className="text-2xl font-semibold tracking-tight">Run detail</h1>
      </header>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Failed to load metric</AlertTitle>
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
      ) : (
        <>
          <DetailContent detail={query.data} />
          <PastRunsCard itemId={query.data.item_id} />
        </>
      )}
    </div>
  );
}

function DetailContent({ detail }: { detail: MetricDetail }) {
  return (
    <div className="grid gap-4 md:grid-cols-2">
      <Card className="md:col-span-2">
        <CardHeader>
          <CardTitle className="flex items-center gap-3">
            <span className="text-base font-medium">{detail.item_id}</span>
            <StatusBadge status={detail.status} />
          </CardTitle>
        </CardHeader>
        <CardContent>
          <dl className="grid grid-cols-1 gap-3 text-sm sm:grid-cols-2">
            <Field label="Repo" value={detail.repo} />
            <Field
              label="Issue URL"
              value={
                detail.issue_url ? (
                  <a
                    href={detail.issue_url}
                    target="_blank"
                    rel="noreferrer"
                    className="text-primary underline-offset-2 hover:underline"
                  >
                    {detail.issue_url}
                  </a>
                ) : (
                  "—"
                )
              }
            />
            <Field label="Issue kind" value={detail.issue_kind || "—"} />
            <Field label="Model" value={detail.model || "—"} />
            <Field label="Exit code" value={String(detail.exit_code)} />
            <Field label="Duration" value={formatDuration(detail.duration_sec)} />
            <Field
              label="Started"
              value={
                <span title={formatRelativeTime(detail.started_at)}>
                  {formatAbsoluteTime(detail.started_at)}
                </span>
              }
            />
            <Field
              label="Finished"
              value={
                <span title={formatRelativeTime(detail.finished_at)}>
                  {formatAbsoluteTime(detail.finished_at)}
                </span>
              }
            />
          </dl>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base font-medium">Tokens</CardTitle>
        </CardHeader>
        <CardContent>
          <dl className="grid grid-cols-2 gap-3 text-sm">
            <Field label="Input" value={formatTokens(detail.input_tokens)} />
            <Field label="Output" value={formatTokens(detail.output_tokens)} />
            <Field label="Cache read" value={formatTokens(detail.cache_read)} />
            <Field label="Cache write" value={formatTokens(detail.cache_write)} />
          </dl>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base font-medium">Log file</CardTitle>
        </CardHeader>
        <CardContent>
          <LogPath path={detail.log_file} />
        </CardContent>
      </Card>
    </div>
  );
}

function Field({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div>
      <dt className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
        {label}
      </dt>
      <dd className="break-all">{value}</dd>
    </div>
  );
}

function PastRunsCard({ itemId }: { itemId: string }) {
  const query = useItemRunsHistory(itemId);

  const total = query.data
    ? query.data.meta.impl_count + query.data.meta.qa_count
    : 0;

  return (
    <Card className="md:col-span-2">
      <CardHeader>
        <CardTitle className="text-base font-medium">
          Past runs{query.data ? ` (${total})` : ""}
          {query.data?.meta.truncated && (
            <span className="ml-2 text-xs font-normal text-muted-foreground">
              — showing first 100; older runs not displayed
            </span>
          )}
        </CardTitle>
      </CardHeader>
      <CardContent>
        {query.isPending ? (
          <p className="text-sm text-muted-foreground" role="status">
            Loading…
          </p>
        ) : query.isError ? (
          <p className="text-sm text-destructive">Failed to load past runs.</p>
        ) : query.data.data.length === 0 ? (
          <p className="text-sm text-muted-foreground">No past runs yet.</p>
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
      </CardContent>
    </Card>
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

function LogPath({ path }: { path: string | null }) {
  const [copied, setCopied] = useState(false);

  if (!path) {
    return (
      <p className="text-sm text-muted-foreground">No log file found for this run.</p>
    );
  }

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(path);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      setCopied(false);
    }
  };

  return (
    <div className="flex items-start gap-2">
      <code className="flex-1 break-all rounded-md bg-muted px-2 py-1.5 font-mono text-xs">
        {path}
      </code>
      <Button
        type="button"
        variant="outline"
        size="sm"
        onClick={handleCopy}
        aria-label="Copy log file path"
      >
        {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
        {copied ? "Copied" : "Copy"}
      </Button>
    </div>
  );
}
