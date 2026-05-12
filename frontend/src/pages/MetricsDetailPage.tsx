import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { ArrowLeft, Copy, Check } from "lucide-react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { StatusBadge } from "@/components/StatusBadge";
import {
  formatAbsoluteTime,
  formatDuration,
  formatRelativeTime,
  formatTokens,
} from "@/lib/format";
import { useMetric } from "@/hooks";
import type { MetricDetail } from "@/schemas";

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
        <DetailContent detail={query.data} />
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
            <Field
              label="Duration"
              value={formatDuration(detail.duration_sec)}
            />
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

function LogPath({ path }: { path: string | null }) {
  const [copied, setCopied] = useState(false);

  if (!path) {
    return (
      <p className="text-sm text-muted-foreground">
        No log file found for this run.
      </p>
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
