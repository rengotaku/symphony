import type { APICallStatRow, RateLimitRow, SysEventsSummaryResponse } from "@/schemas";

function formatResetIn(resetAt: string): string {
  if (!resetAt) return "—";
  const diff = new Date(resetAt).getTime() - Date.now();
  if (diff <= 0) return "まもなく";
  const mins = Math.ceil(diff / 60_000);
  return mins >= 60 ? `${Math.floor(mins / 60)}h ${mins % 60}m 後` : `${mins}m 後`;
}

function RateLimitBar({ row }: { row: RateLimitRow }) {
  const pct = row.limit > 0 ? (row.remaining / row.limit) * 100 : 100;
  const isLow = pct < 10;
  return (
    <div className="flex items-center gap-3">
      <span className="w-16 font-mono text-xs">{row.resource}</span>
      <div className="relative h-2 w-32 overflow-hidden rounded-full bg-muted">
        <div
          className={`h-full rounded-full transition-all ${isLow ? "bg-destructive" : "bg-primary"}`}
          style={{ width: `${Math.max(0, Math.min(100, pct))}%` }}
        />
      </div>
      <span
        className={`font-mono text-xs ${isLow ? "font-semibold text-destructive" : ""}`}
      >
        {row.remaining.toLocaleString()} / {row.limit.toLocaleString()}
      </span>
      <span className="text-xs text-muted-foreground">
        ({formatResetIn(row.reset_at)} リセット)
      </span>
    </div>
  );
}

function RateLimitPanel({ rows }: { rows: RateLimitRow[] }) {
  return (
    <div className="space-y-1.5">
      <p className="text-xs font-medium text-muted-foreground">
        Rate Limit (最新スナップショット)
      </p>
      {rows.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          未取得（daemon 起動後に更新されます）
        </p>
      ) : (
        rows.map((r) => <RateLimitBar key={r.resource} row={r} />)
      )}
    </div>
  );
}

function OpBreakdownTable({ rows }: { rows: APICallStatRow[] }) {
  return (
    <div className="space-y-1">
      <p className="text-xs font-medium text-muted-foreground">op 別 breakdown</p>
      {rows.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          選択期間内に対象 op の記録がありません。
        </p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b text-left text-muted-foreground">
                <th className="pb-1 pr-4 font-normal">Op</th>
                <th className="pb-1 pr-4 text-right font-normal">件数</th>
                <th className="pb-1 text-right font-normal">エラー</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((ac) => (
                <tr key={ac.op}>
                  <td className="py-0.5 pr-4 font-mono">{ac.op}</td>
                  <td className="py-0.5 pr-4 text-right">{ac.count.toLocaleString()}</td>
                  <td
                    className={`py-0.5 text-right ${ac.error_count > 0 ? "font-semibold text-destructive" : "text-muted-foreground"}`}
                  >
                    {ac.error_count > 0 ? ac.error_count.toLocaleString() : "—"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="text-[10px] text-muted-foreground">
        op 別 breakdown は <code>sys_events</code> 由来（指定オペレーションのみ集計）。
        上のチャート（<code>gh</code> CLI 全呼び出し）と合計が一致しないことがあります。
      </p>
    </div>
  );
}

interface GitHubApiBreakdownProps {
  summary: SysEventsSummaryResponse;
}

export function GitHubApiBreakdown({ summary }: GitHubApiBreakdownProps) {
  return (
    <div
      className="space-y-4 rounded-md border bg-card p-4"
      data-testid="github-api-breakdown"
    >
      <RateLimitPanel rows={summary.rate_limit} />
      <OpBreakdownTable rows={summary.api_calls} />
    </div>
  );
}
