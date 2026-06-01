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
import { getJournalCrashes, getJournalWindow, getJournalSegments } from "@/api";
import { markerKindLabel, markerKindColor } from "@/schemas";
import type { CrashEvent, JournalWindowEntry, JournalSegment } from "@/schemas";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";

const WINDOW_OPTIONS = [1, 5, 15] as const;

function MarkerBadge({ kind }: { kind: string }) {
  const label = markerKindLabel[kind] ?? kind;
  const color =
    markerKindColor[kind] ??
    "bg-gray-100 text-gray-800 dark:bg-gray-900/30 dark:text-gray-300";
  return (
    <span
      className={`inline-flex items-center rounded px-1.5 py-0.5 text-xs font-medium ${color}`}
    >
      {label}
    </span>
  );
}

function WarningBanner({ warning }: { warning: string | null }) {
  if (!warning) return null;
  return (
    <Alert>
      <AlertTitle>journalctl unavailable</AlertTitle>
      <AlertDescription className="text-xs">{warning}</AlertDescription>
    </Alert>
  );
}

function WindowView({
  crash,
  windowMinutes,
  onClose,
}: {
  crash: CrashEvent;
  windowMinutes: number;
  onClose: () => void;
}) {
  const query = useQuery({
    queryKey: ["journal-window", crash.ts, windowMinutes],
    queryFn: () => getJournalWindow({ around: crash.ts, minutes: windowMinutes }),
  });

  return (
    <div className="space-y-3 rounded-md border p-4">
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-medium">
          ±{windowMinutes} 分のログ — <MarkerBadge kind={crash.kind} />
          <span className="ml-2 font-mono text-xs text-muted-foreground">
            {formatAbsoluteTime(crash.ts)}
          </span>
        </h3>
        <div className="flex items-center gap-2">
          <span className="text-xs text-muted-foreground">Window:</span>
          {WINDOW_OPTIONS.map((m) => (
            <Button
              key={m}
              size="sm"
              variant="ghost"
              className="h-6 px-2 text-xs"
              disabled
            >
              {m}m
            </Button>
          ))}
          <Button
            size="sm"
            variant="ghost"
            className="h-6 px-2 text-xs"
            onClick={onClose}
          >
            ✕
          </Button>
        </div>
      </div>

      {query.isPending ? (
        <p className="text-xs text-muted-foreground">Loading…</p>
      ) : query.isError ? (
        <p className="text-xs text-destructive">
          {query.error instanceof Error ? query.error.message : "Failed to load"}
        </p>
      ) : query.data.data.length === 0 ? (
        <p className="text-xs text-muted-foreground">No entries in this window.</p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-48">時刻</TableHead>
                <TableHead className="w-14">Pri</TableHead>
                <TableHead className="w-20">PID</TableHead>
                <TableHead>Message</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.data.map((e: JournalWindowEntry, i: number) => (
                <TableRow
                  key={i}
                  id={e.is_crash_marker ? `marker-${i}` : undefined}
                  className={e.is_crash_marker ? "bg-destructive/10 font-medium" : ""}
                >
                  <TableCell className="font-mono text-xs">
                    {formatAbsoluteTime(e.ts)}
                  </TableCell>
                  <TableCell className="text-xs">{e.priority}</TableCell>
                  <TableCell className="font-mono text-xs">{e.pid || "—"}</TableCell>
                  <TableCell className="max-w-lg font-mono text-xs">
                    {e.is_crash_marker && e.marker_kind && (
                      <span className="mr-2">
                        <MarkerBadge kind={e.marker_kind} />
                      </span>
                    )}
                    <span className="break-all">{e.message}</span>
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

function SegmentsView() {
  const query = useQuery({
    queryKey: ["journal-segments"],
    queryFn: getJournalSegments,
    staleTime: 1000 * 60,
  });

  if (query.isPending)
    return <p className="text-xs text-muted-foreground">Loading segments…</p>;
  if (query.isError)
    return (
      <p className="text-xs text-destructive">
        {query.error instanceof Error ? query.error.message : "Failed to load segments"}
      </p>
    );
  if (query.data.data.length === 0) return null;

  return (
    <div className="space-y-2">
      <h2 className="text-sm font-semibold text-muted-foreground">Restart セグメント</h2>
      <div className="overflow-x-auto rounded-md border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-20">Counter</TableHead>
              <TableHead className="w-48">開始</TableHead>
              <TableHead className="w-48">終了</TableHead>
              <TableHead>Crash マーカー</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {query.data.data.map((seg: JournalSegment, i: number) => (
              <TableRow key={i}>
                <TableCell className="text-xs font-mono">
                  #{seg.restart_counter}
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {formatAbsoluteTime(seg.started_at)}
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {seg.stopped_at ? (
                    formatAbsoluteTime(seg.stopped_at)
                  ) : (
                    <span className="text-green-600">running</span>
                  )}
                </TableCell>
                <TableCell>
                  {seg.crash_kinds.length === 0 ? (
                    <span className="text-xs text-muted-foreground">なし</span>
                  ) : (
                    <span className="flex flex-wrap gap-1">
                      {seg.crash_kinds.map((k) => (
                        <MarkerBadge key={k} kind={k} />
                      ))}
                    </span>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </div>
  );
}

export function CrashLogPage() {
  const [selectedCrash, setSelectedCrash] = useState<CrashEvent | null>(null);
  const [windowMinutes, setWindowMinutes] = useState(5);

  const crashQuery = useQuery({
    queryKey: ["journal-crashes"],
    queryFn: getJournalCrashes,
    staleTime: 1000 * 30,
    refetchInterval: 60_000,
  });

  function handleCrashClick(crash: CrashEvent) {
    if (selectedCrash?.ts === crash.ts && selectedCrash?.kind === crash.kind) {
      setSelectedCrash(null);
    } else {
      setSelectedCrash(crash);
    }
  }

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Crash Log</h1>
        <span className="text-xs text-muted-foreground">
          {crashQuery.isFetching ? "取得中…" : ""}
        </span>
      </header>

      <p className="text-sm text-muted-foreground">
        symphony-daemon の systemd journal から crash 周辺ログを表示します。 panic / OOM /
        SIGSEGV / systemd 制御メッセージを検出してタイムラインに表示します。
      </p>

      <WarningBanner warning={crashQuery.data?.warning ?? null} />

      {crashQuery.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Crash Log の取得に失敗しました</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {crashQuery.error instanceof Error
                ? crashQuery.error.message
                : "Unknown error"}
            </span>
            <Button size="sm" variant="outline" onClick={() => crashQuery.refetch()}>
              Retry
            </Button>
          </AlertDescription>
        </Alert>
      ) : crashQuery.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : crashQuery.data.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          {crashQuery.data.warning
            ? "journalctl が利用できない環境です。"
            : "Crash イベントは検出されていません。"}
        </p>
      ) : (
        <div className="space-y-4">
          {/* Window minutes selector */}
          <div className="flex items-center gap-2">
            <span className="text-xs text-muted-foreground">Window:</span>
            {WINDOW_OPTIONS.map((m) => (
              <Button
                key={m}
                size="sm"
                variant={windowMinutes === m ? "default" : "outline"}
                className="h-6 px-2 text-xs"
                onClick={() => setWindowMinutes(m)}
              >
                ±{m}m
              </Button>
            ))}
          </div>

          {/* Crash events list */}
          <div className="overflow-x-auto rounded-md border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-56">時刻</TableHead>
                  <TableHead className="w-40">Kind</TableHead>
                  <TableHead className="w-16">Counter</TableHead>
                  <TableHead>Message</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {crashQuery.data.data.map((crash, i) => (
                  <TableRow
                    key={i}
                    className="cursor-pointer hover:bg-muted/50"
                    onClick={() => handleCrashClick(crash)}
                  >
                    <TableCell className="font-mono text-xs">
                      {`${formatAbsoluteTime(crash.ts)} (${formatRelativeTime(crash.ts)})`}
                    </TableCell>
                    <TableCell>
                      <MarkerBadge kind={crash.kind} />
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      #{crash.restart_counter}
                    </TableCell>
                    <TableCell className="max-w-md font-mono text-xs">
                      <span className="block truncate">{crash.message}</span>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>

          {/* Window view for selected crash */}
          {selectedCrash && (
            <WindowView
              crash={selectedCrash}
              windowMinutes={windowMinutes}
              onClose={() => setSelectedCrash(null)}
            />
          )}
        </div>
      )}

      <SegmentsView />
    </div>
  );
}
