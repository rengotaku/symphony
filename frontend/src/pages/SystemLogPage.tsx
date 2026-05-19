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
import { listSysEvents } from "@/api";
import { formatRelativeTime } from "@/lib/format";
import type { SysEventsListResponse } from "@/schemas";

const QUERY_KEY = ["sys-events"];
const PAGE_LIMIT = 200;

export function SystemLogPage() {
  const query = useQuery<SysEventsListResponse>({
    queryKey: QUERY_KEY,
    queryFn: () => listSysEvents({ limit: PAGE_LIMIT }),
    refetchInterval: 15_000,
  });

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">System Log</h1>
        <span className="text-xs text-muted-foreground">
          {query.isFetching ? "取得中…" : ""}
        </span>
      </header>

      <p className="text-sm text-muted-foreground">
        デーモンが記録した API 呼び出し・worktree
        操作のライフサイクルログ（直近 {PAGE_LIMIT} 件）。
      </p>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>System Log の取得に失敗しました</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {query.error instanceof Error
                ? query.error.message
                : "Unknown error"}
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
          まだシステムログがありません。
        </p>
      ) : (
        <>
          <p className="text-xs text-muted-foreground">
            全 {query.data.total} 件中 {query.data.data.length} 件を表示
          </p>
          <div className="overflow-x-auto rounded-md border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-36">時刻</TableHead>
                  <TableHead>Op</TableHead>
                  <TableHead className="w-24">Phase</TableHead>
                  <TableHead className="w-20">Scope</TableHead>
                  <TableHead>対象</TableHead>
                  <TableHead className="w-20 text-right">ms</TableHead>
                  <TableHead className="w-16">Level</TableHead>
                  <TableHead>Error</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {query.data.data.map((row) => (
                  <TableRow
                    key={row.id}
                    className={row.level === "ERROR" ? "bg-destructive/5" : ""}
                  >
                    <TableCell className="font-mono text-xs">
                      <div>{formatRelativeTime(row.ts)}</div>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{row.op}</TableCell>
                    <TableCell className="font-mono text-xs">{row.phase}</TableCell>
                    <TableCell className="text-xs">{row.scope}</TableCell>
                    <TableCell className="font-mono text-xs">
                      {row.target_repo
                        ? row.target_number != null
                          ? `${row.target_repo}#${row.target_number}`
                          : row.target_repo
                        : "—"}
                    </TableCell>
                    <TableCell className="text-right text-xs">
                      {row.duration_ms > 0 ? row.duration_ms : "—"}
                    </TableCell>
                    <TableCell>
                      <span
                        className={`text-xs font-medium ${
                          row.level === "ERROR"
                            ? "text-destructive"
                            : "text-muted-foreground"
                        }`}
                      >
                        {row.level}
                      </span>
                    </TableCell>
                    <TableCell className="max-w-xs truncate text-xs text-destructive">
                      {row.error || ""}
                    </TableCell>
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
