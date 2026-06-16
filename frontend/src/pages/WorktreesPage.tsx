import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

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
import {
  addWorktree,
  cloneWorktree,
  listGCCandidates,
  listGCHistory,
  listWorktrees,
  removeAllGCCandidates,
  removeWorktree,
  triggerGCScan,
} from "@/api";
import { formatAbsoluteTime } from "@/lib/format";
import type { GCBadge, GCCandidateRow, WorktreeRow } from "@/schemas";

const QUERY_KEY = ["worktrees"];
const PAGE_SIZE = 20;

interface Toast {
  kind: "success" | "error";
  message: string;
}

// parseIssueNumber extracts the parent issue number from a symphony-convention
// branch name (feat/issue-<N>-<hash> or feat/issue-<N>). Returns null for all
// other branch names. Mirrors bot.ParseParentIssueFromBranch on the Go side.
function parseIssueNumber(branch: string): number | null {
  const m = branch.match(/^feat\/issue-(\d+)(?:-[A-Za-z0-9]+)?$/);
  if (!m) return null;
  const n = parseInt(m[1], 10);
  return n > 0 ? n : null;
}

// prNumberFromURL extracts the PR number from a GitHub pull URL.
// Returns the raw URL when the pattern does not match.
function prNumberFromURL(url: string): string {
  const m = url.match(/\/pull\/(\d+)(?:[/?#]|$)/);
  return m ? m[1] : url;
}

const GC_QUERY_KEY = ["worktrees", "gc", "candidates"];

export function WorktreesPage() {
  const queryClient = useQueryClient();
  const query = useQuery<WorktreeRow[]>({
    queryKey: QUERY_KEY,
    queryFn: () => listWorktrees(),
  });
  const gcQuery = useQuery({
    queryKey: GC_QUERY_KEY,
    queryFn: () => listGCCandidates(),
  });

  const [toast, setToast] = useState<Toast | null>(null);
  const [pendingDelete, setPendingDelete] = useState<WorktreeRow | null>(null);
  const [highlightedPath, setHighlightedPath] = useState<string | null>(null);
  const [statusFilter, setStatusFilter] = useState<GCBadge | null>(null);
  const [pendingBulkDelete, setPendingBulkDelete] = useState(false);

  function announce(t: Toast) {
    setToast(t);
    if (typeof window !== "undefined") {
      window.setTimeout(() => setToast(null), 4000);
    }
  }

  const removeMutation = useMutation({
    mutationFn: (path: string) => removeWorktree(path),
    onSuccess: (_data, path) => {
      announce({ kind: "success", message: `Removed ${path}` });
      void queryClient.invalidateQueries({ queryKey: QUERY_KEY });
    },
    onError: (err: Error) => {
      announce({ kind: "error", message: err.message });
    },
    onSettled: () => setPendingDelete(null),
  });

  const scanMutation = useMutation({
    mutationFn: () => triggerGCScan(),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: GC_QUERY_KEY });
    },
    onError: (err: Error) => {
      announce({ kind: "error", message: err.message });
    },
  });

  const gcCandidatesByPath = useMemo(() => {
    const m = new Map<string, GCCandidateRow>();
    for (const row of gcQuery.data?.data ?? []) {
      m.set(row.path, row);
    }
    return m;
  }, [gcQuery.data]);

  const gcCandidatePaths = useMemo(
    () =>
      (gcQuery.data?.data ?? []).filter((r) => r.badge === "GC候補").map((r) => r.path),
    [gcQuery.data]
  );

  const bulkRemoveMutation = useMutation({
    mutationFn: (paths: string[]) => removeAllGCCandidates(paths),
    onSuccess: (result) => {
      const removedCount = result.removed.length;
      const failedCount = result.failed.length;
      if (failedCount === 0) {
        announce({
          kind: "success",
          message: `${removedCount} 件の GC候補を削除しました`,
        });
      } else {
        announce({
          kind: "error",
          message: `${removedCount} 件削除・${failedCount} 件失敗。失敗: ${result.failed.map((f) => f.error).join(", ")}`,
        });
      }
      void queryClient.invalidateQueries({ queryKey: QUERY_KEY });
      void queryClient.invalidateQueries({ queryKey: GC_QUERY_KEY });
      if (statusFilter === "GC候補") setStatusFilter(null);
    },
    onError: (err: Error) => {
      announce({ kind: "error", message: err.message });
    },
    onSettled: () => setPendingBulkDelete(false),
  });

  const gcMode = gcQuery.data?.mode ?? "dry_run";
  const showBulkDeleteButton =
    statusFilter === "GC候補" && gcMode === "auto_delete" && gcCandidatePaths.length > 0;

  return (
    <div className="space-y-8">
      <header className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">Worktrees</h1>
        <span className="text-xs text-muted-foreground">
          {query.isFetching ? "取得中…" : ""}
        </span>
      </header>

      {toast ? (
        <Alert variant={toast.kind === "error" ? "destructive" : "default"}>
          <AlertTitle>{toast.kind === "error" ? "Error" : "OK"}</AlertTitle>
          <AlertDescription className="break-all">{toast.message}</AlertDescription>
        </Alert>
      ) : null}

      <CloneForm
        onResult={(msg) => {
          announce({ kind: "success", message: msg });
          void queryClient.invalidateQueries({ queryKey: QUERY_KEY });
        }}
        onError={(msg) => announce({ kind: "error", message: msg })}
      />

      <AddForm
        onResult={(msg) => {
          announce({ kind: "success", message: msg });
          void queryClient.invalidateQueries({ queryKey: QUERY_KEY });
        }}
        onError={(msg) => announce({ kind: "error", message: msg })}
        onAdded={(path) => setHighlightedPath(path)}
      />

      <section className="space-y-2">
        <div className="flex items-center justify-between gap-3">
          <h2 className="text-lg font-medium">Current worktrees</h2>
          {showBulkDeleteButton ? (
            <Button
              size="sm"
              variant="destructive"
              onClick={() => setPendingBulkDelete(true)}
              disabled={bulkRemoveMutation.isPending}
            >
              {bulkRemoveMutation.isPending
                ? "削除中…"
                : `GC候補を一括削除 (${gcCandidatePaths.length} 件)`}
            </Button>
          ) : null}
        </div>
        {gcQuery.data ? (
          <GCSummaryChips
            data={gcQuery.data.data}
            mode={gcQuery.data.mode}
            onScan={() => scanMutation.mutate()}
            scanning={scanMutation.isPending}
            statusFilter={statusFilter}
            onFilterChange={(badge) =>
              setStatusFilter((prev) => (prev === badge ? null : badge))
            }
          />
        ) : null}
        {query.isError ? (
          <Alert variant="destructive">
            <AlertTitle>Failed to load worktrees</AlertTitle>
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
            worktree がまだありません。上のフォームから clone してください。
          </p>
        ) : (
          <WorktreeTable
            rows={query.data}
            removeMutation={removeMutation}
            pendingDelete={pendingDelete}
            onRequestRemove={setPendingDelete}
            highlightedPath={highlightedPath}
            onHighlightConsumed={() => setHighlightedPath(null)}
            gcCandidatesByPath={gcCandidatesByPath}
            statusFilter={statusFilter}
          />
        )}
      </section>

      <GCHistorySection />

      {pendingDelete ? (
        <ConfirmRemoveModal
          row={pendingDelete}
          onCancel={() => setPendingDelete(null)}
          onConfirm={() => removeMutation.mutate(pendingDelete.path)}
          busy={removeMutation.isPending}
        />
      ) : null}

      {pendingBulkDelete ? (
        <ConfirmBulkRemoveModal
          count={gcCandidatePaths.length}
          onCancel={() => setPendingBulkDelete(false)}
          onConfirm={() => bulkRemoveMutation.mutate(gcCandidatePaths)}
          busy={bulkRemoveMutation.isPending}
        />
      ) : null}
    </div>
  );
}

interface WorktreeTableProps {
  rows: WorktreeRow[];
  removeMutation: ReturnType<typeof useMutation<void, Error, string>>;
  pendingDelete: WorktreeRow | null;
  onRequestRemove: (row: WorktreeRow) => void;
  highlightedPath: string | null;
  onHighlightConsumed: () => void;
  gcCandidatesByPath?: Map<string, GCCandidateRow>;
  statusFilter?: GCBadge | null;
}

function WorktreeTable({
  rows,
  removeMutation,
  pendingDelete,
  onRequestRemove,
  highlightedPath,
  onHighlightConsumed,
  gcCandidatesByPath,
  statusFilter,
}: WorktreeTableProps) {
  const [userPage, setUserPage] = useState(1);
  const [filterIssueKey, setFilterIssueKey] = useState<string | null>(null);

  // Derive the page containing the highlighted row without calling setState inside an effect.
  const highlightedPage = useMemo(() => {
    if (!highlightedPath) return null;
    const idx = rows.findIndex((r) => r.path === highlightedPath);
    return idx < 0 ? null : Math.floor(idx / PAGE_SIZE) + 1;
  }, [highlightedPath, rows]);

  const currentPage = highlightedPage ?? userPage;

  // After the page has been set (and React re-rendered), scroll to the row.
  useEffect(() => {
    if (!highlightedPath || highlightedPage === null) return;
    const id = window.setTimeout(() => {
      const el = document.querySelector<HTMLElement>(
        `[data-worktree-path="${CSS.escape(highlightedPath)}"]`
      );
      if (el) {
        el.scrollIntoView({ behavior: "smooth", block: "center" });
        onHighlightConsumed();
      }
    }, 80);
    return () => window.clearTimeout(id);
  }, [highlightedPath, highlightedPage, onHighlightConsumed]);

  // Compute issueCount from ALL rows so dup detection is not broken by paging.
  const issueCount = new Map<string, number>();
  for (const wt of rows) {
    const n = parseIssueNumber(wt.branch);
    if (n !== null) {
      const key = `${wt.owner ?? ""}/${wt.repo}#${n}`;
      issueCount.set(key, (issueCount.get(key) ?? 0) + 1);
    }
  }

  // Apply status filter then issue key filter.
  const filteredRows = useMemo(() => {
    let result = rows;
    if (statusFilter) {
      result = result.filter((wt) => {
        const gcRow = gcCandidatesByPath?.get(wt.path);
        return gcRow?.badge === statusFilter;
      });
    }
    if (filterIssueKey) {
      result = result.filter((wt) => {
        const n = parseIssueNumber(wt.branch);
        if (n === null) return false;
        return `${wt.owner ?? ""}/${wt.repo}#${n}` === filterIssueKey;
      });
    }
    return result;
  }, [rows, statusFilter, filterIssueKey, gcCandidatesByPath]);

  function handleBadgeClick(key: string) {
    setFilterIssueKey((prev) => (prev === key ? null : key));
    setUserPage(1);
  }

  const filterIssueNum = filterIssueKey ? filterIssueKey.split("#").pop() : null;

  const totalPages = Math.max(1, Math.ceil(filteredRows.length / PAGE_SIZE));
  const visibleRows = filteredRows.slice(
    (currentPage - 1) * PAGE_SIZE,
    currentPage * PAGE_SIZE
  );

  return (
    <div className="space-y-2">
      {statusFilter ? (
        <div className="flex items-center gap-2 rounded-md border border-sky-500/40 bg-sky-500/5 px-3 py-1.5 text-sm">
          <span className="text-muted-foreground">
            Status フィルタ中:{" "}
            <span className="font-semibold text-sky-700 dark:text-sky-300">
              {statusFilter}
            </span>{" "}
            — {filteredRows.length} 件
          </span>
        </div>
      ) : null}
      {filterIssueKey ? (
        <div className="flex items-center gap-2 rounded-md border border-amber-500/40 bg-amber-500/5 px-3 py-1.5 text-sm">
          <span className="text-muted-foreground">
            フィルタ中:{" "}
            <span className="font-semibold text-amber-700 dark:text-amber-300">
              #{filterIssueNum}
            </span>
          </span>
          <button
            type="button"
            className="ml-auto text-xs text-muted-foreground underline hover:text-foreground"
            onClick={() => {
              setFilterIssueKey(null);
              setUserPage(1);
            }}
          >
            クリア
          </button>
        </div>
      ) : null}
      <div className="overflow-x-auto rounded-md border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-32">Repo</TableHead>
              <TableHead>Branch</TableHead>
              <TableHead className="w-20">重複</TableHead>
              <TableHead>Path</TableHead>
              <TableHead className="w-20">PR</TableHead>
              <TableHead className="w-28">Head</TableHead>
              <TableHead className="w-28">vs main</TableHead>
              <TableHead className="w-40">作成日</TableHead>
              <TableHead className="w-20">GC</TableHead>
              <TableHead className="w-20" aria-label="actions" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {visibleRows.map((wt) => {
              const issueNum = parseIssueNumber(wt.branch);
              const issueKey =
                issueNum !== null ? `${wt.owner ?? ""}/${wt.repo}#${issueNum}` : null;
              const dupCount = issueKey !== null ? (issueCount.get(issueKey) ?? 0) : 0;

              const gcRow = gcCandidatesByPath?.get(wt.path);
              return (
                <TableRow
                  key={wt.path}
                  data-worktree-path={wt.path}
                  className={
                    wt.path === highlightedPath
                      ? "bg-blue-50 dark:bg-blue-950/30 transition-colors duration-700"
                      : gcRow?.badge === "GC候補"
                        ? "bg-red-50 dark:bg-red-950/20"
                        : undefined
                  }
                >
                  <TableCell>{wt.repo}</TableCell>
                  <TableCell className="font-mono text-xs">
                    <div className="flex flex-wrap items-center gap-1">
                      {issueNum !== null && wt.owner ? (
                        <Link
                          to={`/issues/${wt.owner}/${wt.repo}/${issueNum}`}
                          className="text-blue-600 hover:underline dark:text-blue-400"
                        >
                          {wt.branch}
                        </Link>
                      ) : (
                        wt.branch
                      )}
                      {wt.origin === "daemon" && (
                        <span className="inline-flex rounded-md border border-violet-500/40 bg-violet-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-violet-700 dark:text-violet-300">
                          daemon
                        </span>
                      )}
                      {wt.origin === "manual" && (
                        <span className="inline-flex rounded-md border border-emerald-500/40 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-700 dark:text-emerald-300">
                          manual
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    {dupCount > 1 && issueNum !== null && issueKey !== null ? (
                      <button
                        type="button"
                        className={`inline-flex cursor-pointer rounded-md border px-1.5 py-0.5 text-[10px] font-semibold transition-colors ${
                          filterIssueKey === issueKey
                            ? "border-amber-500 bg-amber-500/30 text-amber-800 ring-1 ring-amber-500 dark:text-amber-200"
                            : "border-amber-500/40 bg-amber-500/10 text-amber-700 hover:bg-amber-500/20 dark:text-amber-300"
                        }`}
                        title={`${dupCount} worktrees for #${issueNum}`}
                        aria-pressed={filterIssueKey === issueKey}
                        onClick={() => handleBadgeClick(issueKey)}
                      >
                        {dupCount}× #{issueNum}
                      </button>
                    ) : null}
                  </TableCell>
                  <TableCell className="break-all font-mono text-xs">{wt.path}</TableCell>
                  <TableCell className="font-mono text-xs">
                    {wt.pr_url ? (
                      <a
                        href={wt.pr_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="text-blue-600 hover:underline dark:text-blue-400"
                      >
                        #{prNumberFromURL(wt.pr_url)}
                      </a>
                    ) : null}
                  </TableCell>
                  <TableCell className="font-mono text-xs">
                    {wt.head.slice(0, 7)}
                  </TableCell>
                  <TableCell className="text-xs">
                    <BehindMainCell branch={wt.branch} behindMain={wt.behind_main} />
                  </TableCell>
                  <TableCell className="text-xs">
                    {wt.created_at ? formatAbsoluteTime(wt.created_at) : "—"}
                  </TableCell>
                  <TableCell>
                    {gcRow ? (
                      <GCBadgeChip badge={gcRow.badge} reason={gcRow.reason} />
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <Button
                      size="sm"
                      variant="destructive"
                      disabled={
                        wt.branch === "main" ||
                        (removeMutation.isPending && pendingDelete?.path === wt.path)
                      }
                      onClick={() => onRequestRemove(wt)}
                    >
                      Remove
                    </Button>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </div>
      <WorktreePagination
        page={currentPage}
        totalPages={totalPages}
        total={filteredRows.length}
        onPageChange={setUserPage}
      />
    </div>
  );
}

function BehindMainCell({
  branch,
  behindMain,
}: {
  branch: string;
  behindMain: number | null;
}) {
  if (branch === "main" || behindMain === null) {
    return <span className="text-muted-foreground">—</span>;
  }
  if (behindMain === 0) {
    return (
      <span className="flex items-center gap-1 text-emerald-600 dark:text-emerald-400">
        <span className="inline-block h-1.5 w-1.5 rounded-full bg-emerald-500" />
        up to date
      </span>
    );
  }
  if (behindMain <= 10) {
    return (
      <span className="text-amber-600 dark:text-amber-400">-{behindMain} commits</span>
    );
  }
  return (
    <span className="text-red-600 dark:text-red-400" title="rebase recommended">
      -{behindMain} commits
    </span>
  );
}

function WorktreePagination({
  page,
  totalPages,
  total,
  onPageChange,
}: {
  page: number;
  totalPages: number;
  total: number;
  onPageChange: (p: number) => void;
}) {
  if (totalPages <= 1) return null;

  return (
    <div className="flex items-center justify-between text-sm">
      <span className="text-muted-foreground">
        全 {total} 件 / ページ {page} / {totalPages}
      </span>
      <div className="flex gap-2">
        <Button
          size="sm"
          variant="outline"
          disabled={page <= 1}
          onClick={() => onPageChange(page - 1)}
        >
          Prev
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          Next
        </Button>
      </div>
    </div>
  );
}

interface FormCallbacks {
  onResult: (msg: string) => void;
  onError: (msg: string) => void;
}

function CloneForm({ onResult, onError }: FormCallbacks) {
  const [repo, setRepo] = useState("");
  const [controller, setController] = useState<AbortController | null>(null);

  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const value = repo.trim();
    if (!value) return;
    const ctl = new AbortController();
    setController(ctl);
    try {
      const out = await cloneWorktree(value, { signal: ctl.signal });
      onResult(
        out.created
          ? `Cloned ${out.result.repo} → ${out.result.path}`
          : `Already cloned: ${out.result.repo}`
      );
      setRepo("");
    } catch (err) {
      if ((err as Error)?.name === "AbortError") {
        onError("Clone cancelled");
      } else {
        onError(err instanceof Error ? err.message : "clone failed");
      }
    } finally {
      setController(null);
    }
  }

  const busy = controller !== null;

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">Clone repository</h2>
      <form className="flex items-center gap-2" onSubmit={submit}>
        <Input
          aria-label="Repository (owner/repo or https URL)"
          placeholder="owner/repo or https://github.com/owner/repo"
          value={repo}
          onChange={(e) => setRepo(e.target.value)}
          disabled={busy}
          className="max-w-xl"
        />
        <Button type="submit" disabled={busy || repo.trim().length === 0}>
          {busy ? "Cloning…" : "Clone"}
        </Button>
        {busy ? (
          <Button type="button" variant="outline" onClick={() => controller?.abort()}>
            Cancel
          </Button>
        ) : null}
      </form>
    </section>
  );
}

function AddForm({
  onResult,
  onError,
  onAdded,
}: FormCallbacks & { onAdded?: (path: string) => void }) {
  const [issueURL, setIssueURL] = useState("");
  const [controller, setController] = useState<AbortController | null>(null);

  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const value = issueURL.trim();
    if (!value) return;
    const ctl = new AbortController();
    setController(ctl);
    try {
      const out = await addWorktree(value, { signal: ctl.signal });
      onAdded?.(out.path);
      onResult(`Added ${out.branch} at ${out.path}`);
      setIssueURL("");
    } catch (err) {
      if ((err as Error)?.name === "AbortError") {
        onError("Add cancelled");
      } else {
        onError(err instanceof Error ? err.message : "add failed");
      }
    } finally {
      setController(null);
    }
  }

  const busy = controller !== null;

  return (
    <section className="space-y-2">
      <h2 className="text-lg font-medium">Add issue worktree</h2>
      <form className="flex items-center gap-2" onSubmit={submit}>
        <Input
          aria-label="Issue URL"
          placeholder="https://github.com/owner/repo/issues/123"
          value={issueURL}
          onChange={(e) => setIssueURL(e.target.value)}
          disabled={busy}
          className="max-w-xl"
        />
        <Button type="submit" disabled={busy || issueURL.trim().length === 0}>
          {busy ? "Adding…" : "Add"}
        </Button>
        {busy ? (
          <Button type="button" variant="outline" onClick={() => controller?.abort()}>
            Cancel
          </Button>
        ) : null}
      </form>
    </section>
  );
}

interface ConfirmProps {
  row: WorktreeRow;
  onCancel: () => void;
  onConfirm: () => void;
  busy: boolean;
}

function GCBadgeChip({ badge, reason }: { badge: string; reason: string }) {
  const styles: Record<string, string> = {
    safe: "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
    stale: "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300",
    GC候補: "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300",
    保護: "border-blue-500/40 bg-blue-500/10 text-blue-700 dark:text-blue-300",
  };
  const cls = styles[badge] ?? "";
  return (
    <span
      title={reason}
      className={`inline-flex rounded-md border px-1.5 py-0.5 text-[10px] font-semibold ${cls}`}
    >
      {badge}
    </span>
  );
}

function GCSummaryChips({
  data,
  mode,
  onScan,
  scanning,
  statusFilter,
  onFilterChange,
}: {
  data: GCCandidateRow[];
  mode: string;
  onScan: () => void;
  scanning: boolean;
  statusFilter: GCBadge | null;
  onFilterChange: (badge: GCBadge | null) => void;
}) {
  const counts: Record<string, number> = { safe: 0, stale: 0, GC候補: 0, 保護: 0 };
  for (const row of data) {
    counts[row.badge] = (counts[row.badge] ?? 0) + 1;
  }

  function chipClass(base: string, active: boolean) {
    const ring = active ? " ring-2 ring-offset-1" : "";
    return `inline-flex cursor-pointer items-center rounded-md border px-2 py-0.5 text-xs font-medium transition-opacity${ring} ${base}`;
  }

  function handleChipClick(badge: GCBadge) {
    onFilterChange(statusFilter === badge ? null : badge);
  }

  return (
    <div className="flex flex-wrap items-center gap-2 text-sm">
      <button
        type="button"
        className={`inline-flex cursor-pointer items-center rounded-md border px-2 py-0.5 text-xs font-medium text-muted-foreground transition-opacity${statusFilter === null ? " ring-2 ring-offset-1 ring-foreground/30" : ""}`}
        title="全件表示"
        aria-pressed={statusFilter === null}
        onClick={() => onFilterChange(null)}
      >
        全 {data.length}
      </button>
      <button
        type="button"
        className={chipClass(
          "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 ring-emerald-500/60",
          statusFilter === "safe"
        )}
        title="safe な worktree でフィルタ"
        aria-pressed={statusFilter === "safe"}
        onClick={() => handleChipClick("safe")}
      >
        safe {counts.safe}
      </button>
      <button
        type="button"
        className={chipClass(
          "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300 ring-amber-500/60",
          statusFilter === "stale"
        )}
        title="stale な worktree でフィルタ"
        aria-pressed={statusFilter === "stale"}
        onClick={() => handleChipClick("stale")}
      >
        stale {counts.stale}
      </button>
      <button
        type="button"
        className={chipClass(
          "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300 ring-red-500/60",
          statusFilter === "GC候補"
        )}
        title="GC候補の worktree でフィルタ"
        aria-pressed={statusFilter === "GC候補"}
        onClick={() => handleChipClick("GC候補")}
      >
        GC候補 {counts["GC候補"]}
      </button>
      <button
        type="button"
        className={chipClass(
          "border-blue-500/40 bg-blue-500/10 text-blue-700 dark:text-blue-300 ring-blue-500/60",
          statusFilter === "保護"
        )}
        title="保護された worktree でフィルタ"
        aria-pressed={statusFilter === "保護"}
        onClick={() => handleChipClick("保護")}
      >
        保護 {counts["保護"]}
      </button>
      {mode === "auto_delete" ? (
        <span className="inline-flex items-center rounded-md border border-red-500/60 bg-red-500/15 px-2 py-0.5 text-xs font-semibold text-red-700 dark:text-red-300">
          auto_delete
        </span>
      ) : (
        <span className="inline-flex items-center rounded-md border px-2 py-0.5 text-xs text-muted-foreground">
          dry_run
        </span>
      )}
      <Button
        size="sm"
        variant="outline"
        disabled={scanning}
        onClick={onScan}
        className="ml-1 h-6 px-2 text-xs"
      >
        {scanning ? "スキャン中…" : "Dry-run スキャン"}
      </Button>
    </div>
  );
}

function GCHistorySection() {
  const [open, setOpen] = useState(false);
  const historyQuery = useQuery({
    queryKey: ["worktrees", "gc", "history"],
    queryFn: () => listGCHistory({ limit: 50 }),
    enabled: open,
  });

  return (
    <details open={open} onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}>
      <summary className="cursor-pointer select-none text-lg font-medium">
        GC 履歴
      </summary>
      {open ? (
        <div className="mt-2 space-y-2">
          {historyQuery.isPending ? (
            <p className="text-sm text-muted-foreground">Loading…</p>
          ) : historyQuery.isError ? (
            <Alert variant="destructive">
              <AlertDescription>
                {historyQuery.error instanceof Error
                  ? historyQuery.error.message
                  : "Failed to load GC history"}
              </AlertDescription>
            </Alert>
          ) : historyQuery.data.data.length === 0 ? (
            <p className="text-sm text-muted-foreground">GC 履歴はまだありません。</p>
          ) : (
            <div className="overflow-x-auto rounded-md border">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-44">ts</TableHead>
                    <TableHead className="w-36">op</TableHead>
                    <TableHead>target</TableHead>
                    <TableHead>attrs</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {historyQuery.data.data.map((row, i) => (
                    <TableRow key={i}>
                      <TableCell className="font-mono text-xs">{row.ts}</TableCell>
                      <TableCell className="font-mono text-xs">{row.op}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {row.target_repo}
                        {row.target_number != null ? `#${row.target_number}` : ""}
                      </TableCell>
                      <TableCell className="break-all font-mono text-xs">
                        {row.attrs}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </div>
      ) : null}
    </details>
  );
}

function ConfirmRemoveModal({ row, onCancel, onConfirm, busy }: ConfirmProps) {
  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="confirm-remove-title"
    >
      <div className="w-full max-w-md space-y-4 rounded-md border bg-background p-6 shadow-lg">
        <h3 id="confirm-remove-title" className="text-lg font-semibold">
          Remove worktree?
        </h3>
        <p className="break-all text-sm text-muted-foreground">
          <span className="font-mono">{row.branch}</span> at{" "}
          <span className="font-mono">{row.path}</span>
        </p>
        <p className="text-xs text-muted-foreground">
          ファイルが完全に削除されます。未コミットの変更があれば失われます。
        </p>
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={onConfirm} disabled={busy}>
            {busy ? "Removing…" : "Remove"}
          </Button>
        </div>
      </div>
    </div>
  );
}

interface ConfirmBulkRemoveProps {
  count: number;
  onCancel: () => void;
  onConfirm: () => void;
  busy: boolean;
}

function ConfirmBulkRemoveModal({
  count,
  onCancel,
  onConfirm,
  busy,
}: ConfirmBulkRemoveProps) {
  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="confirm-bulk-remove-title"
    >
      <div className="w-full max-w-md space-y-4 rounded-md border bg-background p-6 shadow-lg">
        <h3 id="confirm-bulk-remove-title" className="text-lg font-semibold">
          GC候補を一括削除?
        </h3>
        <p className="text-sm text-muted-foreground">
          <span className="font-semibold text-red-600 dark:text-red-400">{count} 件</span>{" "}
          の GC候補 worktree を削除します。
        </p>
        <p className="text-xs text-muted-foreground">
          ファイルが完全に削除されます。未コミットの変更があれば失われます。
        </p>
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={onConfirm} disabled={busy}>
            {busy ? "削除中…" : `${count} 件削除`}
          </Button>
        </div>
      </div>
    </div>
  );
}
