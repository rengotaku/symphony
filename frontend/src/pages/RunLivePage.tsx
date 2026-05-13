import { Link, useParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { ConnectionStatusBadge, EventTimeline, HeartbeatPanel } from "@/components";
import { useRunHeartbeat, useRunLogStream } from "@/hooks";

export function RunLivePage() {
  const { runId: rawRunId } = useParams<{ runId: string }>();
  const runId = rawRunId ? decodeURIComponent(rawRunId) : undefined;
  const heartbeatQuery = useRunHeartbeat(runId);
  const stream = useRunLogStream(runId);

  if (!runId) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Invalid run</AlertTitle>
        <AlertDescription>run_id がパスに含まれていません。</AlertDescription>
      </Alert>
    );
  }

  const heartbeatError =
    heartbeatQuery.error instanceof Error ? heartbeatQuery.error.message : null;

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <Link to="/runs/live" className="text-xs text-muted-foreground hover:underline">
            ← Active runs
          </Link>
          <h1 className="font-mono text-xl font-semibold tracking-tight">{runId}</h1>
        </div>
        <div className="flex items-center gap-2">
          <ConnectionStatusBadge status={stream.status} attempt={stream.attempt} />
          {stream.status === "error" ? (
            <button
              type="button"
              onClick={stream.reconnect}
              className="rounded-md border border-current px-2 py-0.5 text-xs font-medium hover:bg-muted"
            >
              再接続
            </button>
          ) : null}
        </div>
      </header>

      {stream.status === "error" && stream.errorMessage ? (
        <Alert variant="destructive">
          <AlertTitle>SSE 切断</AlertTitle>
          <AlertDescription>{stream.errorMessage}</AlertDescription>
        </Alert>
      ) : null}

      <HeartbeatPanel
        heartbeat={heartbeatQuery.data}
        loading={heartbeatQuery.isPending}
        errorMessage={heartbeatError}
      />

      <section aria-label="Hook events timeline" className="space-y-2">
        <h2 className="text-sm font-semibold text-muted-foreground">
          Events (直近 {stream.events.length} 件)
        </h2>
        <EventTimeline events={stream.events} />
      </section>
    </div>
  );
}
