import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { listDetectionEvents } from "@/api";
import { formatAbsoluteTime, formatRelativeTime } from "@/lib/format";
import type { DetectionEventsListResponse } from "@/schemas";

const PAGE_LIMIT = 50;

// Lag threshold above which the row is shown in red (1 hour or more = stale/startup artifact → gray).
const LAG_RED_MS = 60_000;
const LAG_GRAY_MS = 3_600_000;

function formatLag(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  if (m < 60) return rem > 0 ? `${m}m${rem}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM > 0 ? `${h}h${remM}m` : `${h}h`;
}

function lagClass(ms: number): string {
  if (ms >= LAG_GRAY_MS) return "text-muted-foreground";
  if (ms >= LAG_RED_MS) return "font-semibold text-destructive";
  return "";
}

function KindBadge({ kind }: { kind: string }) {
  if (kind === "reaction") {
    return (
      <span className="rounded px-1.5 py-0.5 text-xs font-medium bg-amber-100 text-amber-800">
        reaction
      </span>
    );
  }
  if (kind === "synthetic") {
    return (
      <span className="rounded px-1.5 py-0.5 text-xs font-medium bg-purple-100 text-purple-800">
        synthetic
      </span>
    );
  }
  return (
    <span className="rounded px-1.5 py-0.5 text-xs font-medium bg-blue-100 text-blue-800">
      comment
    </span>
  );
}

function attrsUser(attrs: string): string {
  try {
    const parsed = JSON.parse(attrs) as Record<string, unknown>;
    if (typeof parsed.user_login === "string") return parsed.user_login;
  } catch {
    // ignore
  }
  return "—";
}

function attrsContent(kind: string, attrs: string): string {
  if (kind !== "reaction") return "—";
  try {
    const parsed = JSON.parse(attrs) as Record<string, unknown>;
    if (typeof parsed.content === "string") return parsed.content;
  } catch {
    // ignore
  }
  return "—";
}

const skipReasonLabel: Record<string, string> = {
  no_mention: "メンション未検出",
  author_not_allowed: "送信者対象外",
  scope_missing: "スコープ未設定",
  external_pr_parent_unknown: "PR 親 Issue 不明",
  scope_missing_pr: "PR 親 Issue がスコープ外",
  shutdown: "シャットダウン",
  not_rocket_reaction: "🚀 以外の reaction",
  reactor_not_allowed: "reaction 送信者対象外",
  duplicate_rocket: "🚀 重複",
  throttle_skipped: "throttle skip (turn cap)",
  session_limit_only: "session limit のみ",
};

function SkipReasonBadge({ reason }: { reason: string }) {
  if (!reason) return <span className="text-muted-foreground">—</span>;
  const label = skipReasonLabel[reason] ?? reason;
  return (
    <span className="rounded px-1.5 py-0.5 text-xs font-medium bg-slate-100 text-slate-600">
      処理対象外（{label}）
    </span>
  );
}

// skipReasonFilterOptions defines the filter segments for the "区分" filter (#517).
// "" = all rows, "__none__" = no skip_reason (genuine completions),
// specific values filter by skip_reason.
const SKIP_REASON_FILTER_OPTIONS = [
  { value: "", label: "すべて" },
  { value: "__none__", label: "実質完了" },
  { value: "session_limit_only", label: "session limit のみ" },
  { value: "throttle_skipped", label: "throttle skip" },
] as const;

export function DetectionLogPage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const [offset, setOffset] = useState(0);
  // デフォルト ON: synthetic を非表示にして既存 UX を維持する (#450)
  const [excludeSynthetic, setExcludeSynthetic] = useState(true);
  // デフォルト "": 全行を表示。"__none__" で実質完了のみ、reason値でスキップ種別絞込み (#517)
  const [skipReasonFilter, setSkipReasonFilter] = useState("");
  // デフォルト false: no_mention 行を非表示。true にすると opt-in で表示 (#579)
  const [showNoMention, setShowNoMention] = useState(false);

  const kindFilter = searchParams.get("kind") ?? "";
  const threadKeyFilter = searchParams.get("thread_key") ?? "";
  const [minLagInput, setMinLagInput] = useState(searchParams.get("min_lag_ms") ?? "");

  const minLagMs =
    minLagInput !== "" && !Number.isNaN(Number(minLagInput))
      ? Number(minLagInput)
      : undefined;

  const query = useQuery<DetectionEventsListResponse>({
    queryKey: [
      "detection-events",
      {
        limit: PAGE_LIMIT,
        offset,
        kindFilter,
        threadKeyFilter,
        minLagMs,
        excludeSynthetic,
        skipReasonFilter,
        showNoMention,
      },
    ],
    queryFn: () =>
      listDetectionEvents({
        limit: PAGE_LIMIT,
        offset,
        kind: kindFilter || undefined,
        thread_key: threadKeyFilter || undefined,
        min_lag_ms: minLagMs,
        exclude_synthetic: excludeSynthetic || undefined,
        skip_reason: skipReasonFilter || undefined,
        exclude_no_mention: skipReasonFilter === "" && !showNoMention ? true : undefined,
      }),
    placeholderData: (previous) => previous,
    refetchInterval: offset === 0 ? 15_000 : false,
  });

  function setKind(k: string) {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (k) next.set("kind", k);
      else next.delete("kind");
      return next;
    });
    setOffset(0);
  }

  function clearFilters() {
    setSearchParams({});
    setMinLagInput("");
    setExcludeSynthetic(true);
    setSkipReasonFilter("");
    setShowNoMention(false);
    setOffset(0);
  }

  const hasFilters =
    !!kindFilter ||
    !!threadKeyFilter ||
    minLagMs !== undefined ||
    !excludeSynthetic ||
    !!skipReasonFilter ||
    showNoMention;

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Detection Log</h1>
        <span className="text-xs text-muted-foreground">
          {query.isFetching ? "取得中…" : ""}
        </span>
      </header>

      <p className="text-sm text-muted-foreground">
        GitHub イベント（reaction / comment）の (1)検知・(2)処理開始・(3)処理完了
        タイムスタンプ履歴。既存の <span className="font-mono">lag_ms</span> は GitHub
        投稿〜検知の差分。ラグが{" "}
        <span className="font-semibold text-destructive">赤</span> = 60s 超、
        <span className="text-muted-foreground"> グレー</span> = 1h
        超（再起動直後の古い観測）。
      </p>

      {/* Filters */}
      <div className="flex flex-wrap items-center gap-3">
        <div className="flex items-center gap-1">
          <span className="text-xs text-muted-foreground">表示:</span>
          <Button
            size="sm"
            variant={excludeSynthetic ? "default" : "outline"}
            className="h-7 px-2 text-xs"
            onClick={() => {
              setExcludeSynthetic(true);
              setOffset(0);
            }}
          >
            ユーザー操作のみ
          </Button>
          <Button
            size="sm"
            variant={!excludeSynthetic ? "default" : "outline"}
            className="h-7 px-2 text-xs"
            onClick={() => {
              setExcludeSynthetic(false);
              setOffset(0);
            }}
          >
            すべて（synthetic 含む）
          </Button>
        </div>

        <div className="flex items-center gap-1">
          <span className="text-xs text-muted-foreground">種別:</span>
          {(["", "reaction", "issue_comment", "synthetic"] as const).map((k) => (
            <Button
              key={k}
              size="sm"
              variant={kindFilter === k ? "default" : "outline"}
              className="h-7 px-2 text-xs"
              onClick={() => setKind(k)}
            >
              {k === ""
                ? "すべて"
                : k === "reaction"
                  ? "reaction"
                  : k === "synthetic"
                    ? "synthetic"
                    : "comment"}
            </Button>
          ))}
        </div>

        <div className="flex items-center gap-1">
          <span className="text-xs text-muted-foreground">区分:</span>
          {SKIP_REASON_FILTER_OPTIONS.map((opt) => (
            <Button
              key={opt.value}
              size="sm"
              variant={skipReasonFilter === opt.value ? "default" : "outline"}
              className="h-7 px-2 text-xs"
              onClick={() => {
                setSkipReasonFilter(opt.value);
                setOffset(0);
              }}
            >
              {opt.label}
            </Button>
          ))}
        </div>

        <label className="flex items-center gap-1.5 cursor-pointer select-none">
          <input
            type="checkbox"
            checked={showNoMention}
            onChange={(e) => {
              setShowNoMention(e.target.checked);
              setOffset(0);
            }}
            aria-label="メンション未検出も表示"
            className="h-3.5 w-3.5 accent-primary"
          />
          <span className="text-xs text-muted-foreground">メンション未検出も表示</span>
        </label>

        <div className="flex items-center gap-1">
          <span className="text-xs text-muted-foreground">ラグ ≥ (ms):</span>
          <Input
            className="h-7 w-28 text-xs"
            placeholder="例: 60000"
            value={minLagInput}
            onChange={(e) => {
              setMinLagInput(e.target.value);
              setOffset(0);
            }}
          />
        </div>

        {hasFilters && (
          <Button
            size="sm"
            variant="ghost"
            className="h-7 px-2 text-xs"
            onClick={clearFilters}
          >
            フィルタをクリア
          </Button>
        )}
      </div>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Detection Log の取得に失敗しました</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {query.error instanceof Error ? query.error.message : "Unknown error"}
            </span>
            <Button size="sm" variant="outline" onClick={() => query.refetch()}>
              Retry
            </Button>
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
          {hasFilters
            ? "フィルタ条件に一致する検知履歴がありません。"
            : "まだ検知履歴がありません。daemon が起動すると自動的に記録されます。"}
        </p>
      ) : (
        <>
          <div className="flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              全 {query.data.total} 件中 {offset + 1}〜{offset + query.data.data.length}{" "}
              件を表示
            </p>
            <div className="flex items-center gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={offset === 0}
                onClick={() => setOffset((prev) => Math.max(0, prev - PAGE_LIMIT))}
              >
                Prev
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={offset + query.data.data.length >= query.data.total}
                onClick={() => setOffset((prev) => prev + PAGE_LIMIT)}
              >
                Next
              </Button>
            </div>
          </div>

          <div className="overflow-x-auto rounded-md border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-44">検知時刻 (1)</TableHead>
                  <TableHead className="w-44">処理開始 (2)</TableHead>
                  <TableHead className="w-44">処理完了 (3)</TableHead>
                  <TableHead className="w-24">種別</TableHead>
                  <TableHead className="w-52">状態</TableHead>
                  <TableHead>Issue</TableHead>
                  <TableHead className="w-48">GitHub 時刻</TableHead>
                  <TableHead className="w-24 text-right">ラグ</TableHead>
                  <TableHead>Op</TableHead>
                  <TableHead className="w-24">user</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {query.data.data.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell className="font-mono text-xs" title={row.detected_at}>
                      {formatAbsoluteTime(row.detected_at)}
                      <span className="ml-1 text-muted-foreground">
                        ({formatRelativeTime(row.detected_at)})
                      </span>
                    </TableCell>
                    <TableCell
                      className="font-mono text-xs"
                      title={row.started_at || undefined}
                    >
                      {row.started_at ? (
                        formatAbsoluteTime(row.started_at)
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                    <TableCell
                      className="font-mono text-xs"
                      title={row.completed_at || undefined}
                    >
                      {row.completed_at ? (
                        formatAbsoluteTime(row.completed_at)
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-1">
                        <KindBadge kind={row.kind} />
                        {row.kind === "reaction" && (
                          <span className="text-xs text-muted-foreground">
                            {attrsContent(row.kind, row.attrs)}
                          </span>
                        )}
                      </div>
                    </TableCell>
                    <TableCell>
                      <SkipReasonBadge reason={row.skip_reason} />
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      <button
                        className="hover:underline"
                        onClick={() =>
                          setSearchParams((prev) => {
                            const next = new URLSearchParams(prev);
                            if (next.get("thread_key") === row.thread_key) {
                              next.delete("thread_key");
                            } else {
                              next.set("thread_key", row.thread_key);
                            }
                            return next;
                          })
                        }
                        title={`${row.thread_key} でフィルタ`}
                      >
                        {row.thread_key}
                      </button>
                    </TableCell>
                    <TableCell className="font-mono text-xs text-muted-foreground">
                      {formatAbsoluteTime(row.github_created_at)}
                    </TableCell>
                    <TableCell
                      className={`text-right font-mono text-xs ${lagClass(row.lag_ms)}`}
                    >
                      {formatLag(row.lag_ms)}
                    </TableCell>
                    <TableCell className="font-mono text-xs text-muted-foreground">
                      {row.op}
                    </TableCell>
                    <TableCell className="text-xs">{attrsUser(row.attrs)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        </>
      )}
    </div>
  );
}
