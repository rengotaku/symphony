import { useState } from "react";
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
import { addWorktree, cloneWorktree, listWorktrees, removeWorktree } from "@/api";
import { formatAbsoluteTime } from "@/lib/format";
import type { WorktreeRow } from "@/schemas";

const QUERY_KEY = ["worktrees"];

interface Toast {
  kind: "success" | "error";
  message: string;
}

export function WorktreesPage() {
  const queryClient = useQueryClient();
  const query = useQuery<WorktreeRow[]>({
    queryKey: QUERY_KEY,
    queryFn: () => listWorktrees(),
  });

  const [toast, setToast] = useState<Toast | null>(null);
  const [pendingDelete, setPendingDelete] = useState<WorktreeRow | null>(null);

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
      />

      <section className="space-y-2">
        <h2 className="text-lg font-medium">Current worktrees</h2>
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
          <div className="overflow-x-auto rounded-md border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-32">Repo</TableHead>
                  <TableHead>Branch</TableHead>
                  <TableHead>Path</TableHead>
                  <TableHead className="w-28">Head</TableHead>
                  <TableHead className="w-40">作成日</TableHead>
                  <TableHead className="w-20" aria-label="actions" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {query.data.map((wt) => (
                  <TableRow key={wt.path}>
                    <TableCell>{wt.repo}</TableCell>
                    <TableCell className="font-mono text-xs">{wt.branch}</TableCell>
                    <TableCell className="break-all font-mono text-xs">
                      {wt.path}
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      {wt.head.slice(0, 7)}
                    </TableCell>
                    <TableCell className="text-xs">
                      {wt.created_at ? formatAbsoluteTime(wt.created_at) : "—"}
                    </TableCell>
                    <TableCell>
                      <Button
                        size="sm"
                        variant="destructive"
                        disabled={
                          wt.branch === "main" ||
                          (removeMutation.isPending && pendingDelete?.path === wt.path)
                        }
                        onClick={() => setPendingDelete(wt)}
                      >
                        Remove
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </section>

      {pendingDelete ? (
        <ConfirmRemoveModal
          row={pendingDelete}
          onCancel={() => setPendingDelete(null)}
          onConfirm={() => removeMutation.mutate(pendingDelete.path)}
          busy={removeMutation.isPending}
        />
      ) : null}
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

function AddForm({ onResult, onError }: FormCallbacks) {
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
