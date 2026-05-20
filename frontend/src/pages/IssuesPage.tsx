import { Link } from "react-router-dom";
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
import { listIssues } from "@/api";
import { formatAbsoluteTime, formatRelativeTime, formatTokens } from "@/lib/format";
import { statusLabel } from "@/lib/status";
import type { IssueSummary } from "@/schemas";

const QUERY_KEY = ["issues"];

export function IssuesPage() {
  const query = useQuery<IssueSummary[]>({
    queryKey: QUERY_KEY,
    queryFn: listIssues,
  });

  return (
    <div className="space-y-6">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Issues</h1>
        <span className="text-xs text-muted-foreground">
          {query.isFetching ? "取得中…" : ""}
        </span>
      </header>

      <p className="text-sm text-muted-foreground">
        Symphony が観測した issue 単位の履歴。詳細を開くと worktree と
        メンション/レスポンスのタイムラインが見られます。
      </p>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Issues 取得に失敗しました</AlertTitle>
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
      ) : query.data.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          まだ Symphony が反応した issue がありません。
        </p>
      ) : (
        <div className="overflow-x-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-72">Issue</TableHead>
                <TableHead className="w-32">Status</TableHead>
                <TableHead className="w-24">PR</TableHead>
                <TableHead>最終アクション</TableHead>
                <TableHead className="w-32 text-right">入力 tokens</TableHead>
                <TableHead className="w-32 text-right">出力 tokens</TableHead>
                <TableHead className="w-20" aria-label="actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.map((row) => (
                <TableRow key={row.thread_key}>
                  <TableCell className="font-mono text-xs">
                    {row.owner}/{row.repo}#{row.number}
                  </TableCell>
                  <TableCell>
                    <span className="text-xs">
                      {statusLabel(row.last_seen_status) || "—"}
                    </span>
                  </TableCell>
                  <TableCell className="text-xs">
                    {row.pr_number > 0 ? (
                      <a
                        href={row.pr_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="font-mono text-primary hover:underline"
                      >
                        #{row.pr_number}
                      </a>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                  <TableCell className="text-xs">
                    <div>
                      {row.last_action_at
                        ? formatAbsoluteTime(row.last_action_at)
                        : "—"}
                    </div>
                    {row.last_action_at ? (
                      <div className="text-muted-foreground">
                        {formatRelativeTime(row.last_action_at)}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell className="text-right text-xs">
                    {formatTokens(row.total_input_tokens)}
                  </TableCell>
                  <TableCell className="text-right text-xs">
                    {formatTokens(row.total_output_tokens)}
                  </TableCell>
                  <TableCell>
                    <Button asChild size="sm" variant="outline">
                      <Link to={`/issues/${row.owner}/${row.repo}/${row.number}`}>
                        詳細
                      </Link>
                    </Button>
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
