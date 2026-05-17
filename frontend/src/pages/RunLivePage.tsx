import { Link, useParams, useSearchParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { ConnectionStatusBadge, EventTimeline, HeartbeatPanel } from "@/components";
import { PhaseTimeline } from "@/components/PhaseTimeline";
import { useRunHeartbeat, useRunLogStream } from "@/hooks";

const DEFAULT_MAX_EVENTS = 1000;
const MIN_MAX_EVENTS = 100;
const MAX_MAX_EVENTS = 5000;

function parseAttemptFromRunId(runId: string): number {
  const withoutTs = runId.replace(/-\d+$/, "");
  const m = withoutTs.match(/_attempt-(\d+)$/);
  if (m) {
    const n = parseInt(m[1], 10);
    if (n >= 1) return n;
  }
  return 1;
}

function parseMaxEvents(raw: string | null): number {
  if (!raw) return DEFAULT_MAX_EVENTS;
  const n = parseInt(raw, 10);
  if (!Number.isFinite(n)) return DEFAULT_MAX_EVENTS;
  if (n < MIN_MAX_EVENTS || n > MAX_MAX_EVENTS) return DEFAULT_MAX_EVENTS;
  return n;
}

export function RunLivePage() {
  const { runId: rawRunId } = useParams<{ runId: string }>();
  const runId = rawRunId ? decodeURIComponent(rawRunId) : undefined;
  const [searchParams] = useSearchParams();
  const maxEvents = parseMaxEvents(searchParams.get("max_events"));
  const heartbeatQuery = useRunHeartbeat(runId);
  const stream = useRunLogStream(runId, { maxEvents });
  const attempt = runId ? parseAttemptFromRunId(runId) : 1;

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
          <div className="flex items-center gap-2">
            <h1 className="font-mono text-xl font-semibold tracking-tight">{runId}</h1>
            {attempt >= 2 ? (
              <span
                className="inline-flex rounded-md border border-violet-500/40 bg-violet-500/10 px-2 py-0.5 text-xs font-semibold text-violet-700 dark:text-violet-300"
                aria-label={`attempt ${attempt}`}
              >
                attempt {attempt}
              </span>
            ) : null}
          </div>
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

      <PhaseTimeline segments={stream.phaseTransitions} />

      <section aria-label="Hook events timeline" className="space-y-2">
        <h2 className="text-sm font-semibold text-muted-foreground">
          Events (直近 {stream.events.length} 件)
        </h2>
        <EventTimeline events={stream.events} />
      </section>
    </div>
  );
}
