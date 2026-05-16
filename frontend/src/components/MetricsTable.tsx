import { Link } from "react-router-dom";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { StatusBadge } from "@/components/StatusBadge";
import {
  formatAbsoluteTime,
  formatDuration,
  formatRelativeTime,
  formatTokens,
} from "@/lib/format";
import type { MetricRow } from "@/schemas";

interface MetricsTableProps {
  rows: MetricRow[];
  /** item_id → run_id map for currently active runs. Matching rows get a Live highlight and badge. */
  activeRunMap?: Map<string, string>;
}

function issueLabel(row: MetricRow): string {
  const match = row.issue_url.match(/\/(?:issues|pull)\/(\d+)/);
  if (match) return `#${match[1]}`;
  return row.item_id;
}

/** Returns the last path segment (e.g. "symphony--feat-issue-92-4ef323d1") to keep the column compact. */
function worktreeLabel(path: string): string {
  if (!path) return "—";
  const trimmed = path.replace(/\/$/, "");
  const sep = trimmed.includes("/") ? "/" : "\\";
  const parts = trimmed.split(sep);
  return parts[parts.length - 1] || trimmed;
}

export function MetricsTable({ rows, activeRunMap }: MetricsTableProps) {
  return (
    <div className="overflow-x-auto rounded-md border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Issue</TableHead>
            <TableHead>Repo</TableHead>
            <TableHead>Worktree</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Model</TableHead>
            <TableHead className="text-right">Input</TableHead>
            <TableHead className="text-right">Output</TableHead>
            <TableHead className="text-right">Cache R</TableHead>
            <TableHead className="text-right">Cache W</TableHead>
            <TableHead className="text-right">Duration</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Started</TableHead>
            <TableHead>Finished</TableHead>
            <TableHead aria-label="actions" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => {
            const liveRunId = activeRunMap?.get(row.item_id);
            const isLive = Boolean(liveRunId);
            return (
              <TableRow
                key={row.item_id}
                className={isLive ? "bg-amber-500/10" : undefined}
              >
                <TableCell className="font-medium">
                  <Link
                    to={`/runs/${encodeURIComponent(row.item_id)}`}
                    className="text-primary underline-offset-2 hover:underline"
                  >
                    {issueLabel(row)}
                  </Link>
                </TableCell>
                <TableCell className="whitespace-nowrap">{row.repo}</TableCell>
                <TableCell
                  className="max-w-[160px] truncate font-mono text-xs text-muted-foreground"
                  title={row.worktree_path || undefined}
                >
                  {worktreeLabel(row.worktree_path)}
                </TableCell>
                <TableCell>{row.issue_kind}</TableCell>
                <TableCell className="whitespace-nowrap">{row.model}</TableCell>
                <TableCell className="text-right tabular-nums">
                  {formatTokens(row.input_tokens)}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {formatTokens(row.output_tokens)}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {formatTokens(row.cache_read)}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {formatTokens(row.cache_write)}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {formatDuration(row.duration_sec)}
                </TableCell>
                <TableCell>
                  <StatusBadge status={row.status} />
                </TableCell>
                <TableCell
                  className="whitespace-nowrap"
                  title={formatRelativeTime(row.started_at)}
                >
                  {formatAbsoluteTime(row.started_at)}
                </TableCell>
                <TableCell
                  className="whitespace-nowrap"
                  title={formatRelativeTime(row.finished_at)}
                >
                  {formatAbsoluteTime(row.finished_at)}
                </TableCell>
                <TableCell>
                  {isLive && liveRunId && (
                    <Link
                      to={`/runs/live/${encodeURIComponent(liveRunId)}`}
                      className="inline-flex items-center rounded-md border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[10px] font-semibold text-amber-700 hover:bg-amber-500/20 dark:text-amber-300"
                    >
                      Live →
                    </Link>
                  )}
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
