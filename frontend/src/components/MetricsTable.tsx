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
}

function issueLabel(row: MetricRow): string {
  const match = row.issue_url.match(/\/(?:issues|pull)\/(\d+)/);
  if (match) return `#${match[1]}`;
  return row.item_id;
}

export function MetricsTable({ rows }: MetricsTableProps) {
  return (
    <div className="overflow-x-auto rounded-md border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Issue</TableHead>
            <TableHead>Repo</TableHead>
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
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={row.item_id}>
              <TableCell className="font-medium">
                <Link
                  to={`/runs/${encodeURIComponent(row.item_id)}`}
                  className="text-primary underline-offset-2 hover:underline"
                >
                  {issueLabel(row)}
                </Link>
              </TableCell>
              <TableCell className="whitespace-nowrap">{row.repo}</TableCell>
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
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}
