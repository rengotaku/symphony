import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { IssueEventsTable } from "@/components/IssueEventsTable";
import { getIssueDetail } from "@/api";
import type { IssueDetail } from "@/schemas";

const ALL_EVENTS_LIMIT = 500;

export function IssueEventsAllPage() {
  const params = useParams<{ owner: string; repo: string; number: string }>();
  const owner = params.owner ?? "";
  const repo = params.repo ?? "";
  const number = Number(params.number ?? "");

  const enabled = owner !== "" && repo !== "" && Number.isInteger(number) && number > 0;

  const query = useQuery<IssueDetail>({
    queryKey: ["issues", owner, repo, number, "events-all"],
    queryFn: () => getIssueDetail(owner, repo, number, ALL_EVENTS_LIMIT),
    enabled,
  });

  const detailPath = `/issues/${owner}/${repo}/${number}`;

  if (!enabled) {
    return (
      <Alert variant="destructive">
        <AlertTitle>不正な URL</AlertTitle>
        <AlertDescription>owner / repo / number のいずれかが空です。</AlertDescription>
      </Alert>
    );
  }

  return (
    <div className="space-y-6">
      <header className="space-y-2">
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          <Link to="/issues" className="hover:underline">
            ← Issues
          </Link>
          <span>/</span>
          <Link to={detailPath} className="hover:underline">
            {owner}/{repo}#{number}
          </Link>
        </div>
        <h1 className="text-2xl font-semibold tracking-tight">
          全イベント —{" "}
          <span className="font-mono">
            {owner}/{repo}#{number}
          </span>
        </h1>
      </header>

      {query.isError ? (
        <Alert variant="destructive">
          <AlertTitle>取得に失敗しました</AlertTitle>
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
      ) : (
        <AllEventsTimeline detail={query.data} />
      )}
    </div>
  );
}

function AllEventsTimeline({ detail }: { detail: IssueDetail }) {
  const total = detail.events.length;

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">
        イベント{total > 0 ? ` (${total} 件)` : ""}
        {detail.meta.events_truncated && (
          <span className="ml-2 text-xs font-normal text-muted-foreground">
            — 上位 {ALL_EVENTS_LIMIT} 件を表示
          </span>
        )}
      </h2>
      {detail.events.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          まだ記録されたイベントはありません。
        </p>
      ) : (
        <IssueEventsTable events={detail.events} />
      )}
    </section>
  );
}
