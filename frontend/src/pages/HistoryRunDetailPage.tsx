import { Link, useParams, useSearchParams } from "react-router-dom";
import { useMemo, useState } from "react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { EventTimeline } from "@/components";
import { useHistoryEvents, useHistoryLog } from "@/hooks";
import { parseLogLine, type ParsedLogEvent } from "@/schemas";

// #86 history detail. Past runs are static — no SSE, no incremental
// tailing. The page fetches the whole log file once and renders it
// either as a raw monospace block (default) or parses each JSON line
// through the same `parseLogLine` the live view uses so heartbeats
// and tool_use blocks get the familiar pill-and-summary treatment.

type Tab = "log" | "events";

function parseAllLines(body: string): ParsedLogEvent[] {
  const lines = body.split(/\r?\n/);
  const out: ParsedLogEvent[] = [];
  for (const line of lines) {
    const parsed = parseLogLine(line);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function HistoryRunDetailPage() {
  const { id: rawId } = useParams<{ id: string }>();
  const id = rawId ? decodeURIComponent(rawId) : undefined;

  const [params, setParams] = useSearchParams();
  const tab: Tab = params.get("tab") === "events" ? "events" : "log";
  const [parsedMode, setParsedMode] = useState(true);

  const logQuery = useHistoryLog(id);
  const eventsQuery = useHistoryEvents(id, tab === "events");

  const parsedLog = useMemo<ParsedLogEvent[]>(
    () => (logQuery.data ? parseAllLines(logQuery.data) : []),
    [logQuery.data]
  );
  const parsedEvents = useMemo<ParsedLogEvent[]>(
    () => (eventsQuery.data ? parseAllLines(eventsQuery.data) : []),
    [eventsQuery.data]
  );

  const setTab = (next: Tab) => {
    const merged = new URLSearchParams(params);
    if (next === "log") {
      merged.delete("tab");
    } else {
      merged.set("tab", next);
    }
    setParams(merged, { replace: true });
  };

  if (!id) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Invalid run</AlertTitle>
        <AlertDescription>id がパスに含まれていません。</AlertDescription>
      </Alert>
    );
  }

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <Link
            to="/runs/history"
            className="text-xs text-muted-foreground hover:underline"
          >
            ← History runs
          </Link>
          <h1 className="font-mono text-xl font-semibold tracking-tight">{id}</h1>
        </div>
        <div className="flex items-center gap-1 rounded-md border bg-card p-1">
          <TabButton current={tab} value="log" onClick={() => setTab("log")}>
            Log
          </TabButton>
          <TabButton current={tab} value="events" onClick={() => setTab("events")}>
            Events
          </TabButton>
        </div>
      </header>

      {tab === "log" ? (
        // Log tab: always raw — the .log file is plain stderr text, not structured JSON.
        // Forcing raw display prevents the EventTimeline from misclassifying plain-text lines.
        <LogPanel
          loading={logQuery.isPending}
          error={logQuery.error}
          notFound={
            logQuery.isError && /404|not found|NOT_FOUND/i.test(String(logQuery.error))
          }
          raw={logQuery.data}
          parsed={parsedLog}
          rawOnly
        />
      ) : (
        <LogPanel
          loading={eventsQuery.isPending}
          error={eventsQuery.error}
          notFound={
            eventsQuery.isError &&
            /404|not found|NOT_FOUND/i.test(String(eventsQuery.error))
          }
          raw={eventsQuery.data}
          parsed={parsedEvents}
          parsedMode={parsedMode}
          onToggle={() => setParsedMode((v) => !v)}
          emptyMessage="events.jsonl がありません。"
        />
      )}
    </div>
  );
}

interface LogPanelProps {
  loading: boolean;
  error: unknown;
  notFound: boolean;
  raw: string | undefined;
  parsed: ParsedLogEvent[];
  /** When true, always shows raw text and hides the parsed/raw toggle button. */
  rawOnly?: boolean;
  parsedMode?: boolean;
  onToggle?: () => void;
  emptyMessage?: string;
}

function LogPanel({
  loading,
  error,
  notFound,
  raw,
  parsed,
  rawOnly = false,
  parsedMode = false,
  onToggle,
  emptyMessage = "ログがありません。",
}: LogPanelProps) {
  if (loading) {
    return (
      <p className="text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }
  if (notFound) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Not found</AlertTitle>
        <AlertDescription>該当するファイルが見つかりません。</AlertDescription>
      </Alert>
    );
  }
  if (error) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Failed to load</AlertTitle>
        <AlertDescription>
          {error instanceof Error ? error.message : "Unknown error"}
        </AlertDescription>
      </Alert>
    );
  }
  if (!raw || raw.length === 0) {
    return (
      <p
        className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
        role="status"
      >
        {emptyMessage}
      </p>
    );
  }
  const effectiveParsedMode = rawOnly ? false : parsedMode;
  return (
    <section className="space-y-2">
      <div className="flex items-center justify-between">
        <p className="text-xs text-muted-foreground">{parsed.length} 行</p>
        {!rawOnly && (
          <button
            type="button"
            onClick={onToggle}
            className="rounded-md border border-input px-2 py-0.5 text-xs hover:bg-muted"
          >
            {parsedMode ? "Raw 表示" : "整形表示"}
          </button>
        )}
      </div>
      {effectiveParsedMode ? (
        <EventTimeline events={parsed} emptyMessage={emptyMessage} />
      ) : (
        <pre
          className="max-h-[40rem] overflow-auto rounded-md border bg-card p-3 font-mono text-xs leading-5 whitespace-pre-wrap"
          data-testid="raw-log"
        >
          {raw}
        </pre>
      )}
    </section>
  );
}

function TabButton({
  current,
  value,
  onClick,
  children,
}: {
  current: Tab;
  value: Tab;
  onClick: () => void;
  children: React.ReactNode;
}) {
  const active = current === value;
  return (
    <button
      type="button"
      onClick={onClick}
      className={
        "rounded-md px-3 py-1 text-xs font-medium transition-colors " +
        (active
          ? "bg-primary text-primary-foreground"
          : "text-muted-foreground hover:bg-muted")
      }
    >
      {children}
    </button>
  );
}
