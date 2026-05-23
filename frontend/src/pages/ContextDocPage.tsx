import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { listContextDocs, getContextDocFile } from "@/api/context_docs";
import type { ContextDocsList } from "@/schemas/context_docs";

export function ContextDocPage() {
  const params = useParams<{ owner: string; repo: string; number: string }>();
  const owner = params.owner ?? "";
  const repo = params.repo ?? "";
  const number = Number(params.number ?? "");

  const enabled = owner !== "" && repo !== "" && Number.isInteger(number) && number > 0;

  const listQuery = useQuery<ContextDocsList>({
    queryKey: ["context-docs", owner, repo, number],
    queryFn: () => listContextDocs(owner, repo, number),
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
          Context Docs —{" "}
          <span className="font-mono">
            {owner}/{repo}#{number}
          </span>
        </h1>
      </header>

      {listQuery.isError ? (
        <Alert variant="destructive">
          <AlertTitle>取得に失敗しました</AlertTitle>
          <AlertDescription className="flex items-center justify-between gap-3">
            <span className="break-all">
              {listQuery.error instanceof Error
                ? listQuery.error.message
                : "Unknown error"}
            </span>
            <Button size="sm" variant="outline" onClick={() => listQuery.refetch()}>
              Retry
            </Button>
          </AlertDescription>
        </Alert>
      ) : listQuery.isPending ? (
        <p className="text-sm text-muted-foreground" role="status">
          Loading…
        </p>
      ) : (
        <ContextDocsViewer
          owner={owner}
          repo={repo}
          number={number}
          list={listQuery.data}
        />
      )}
    </div>
  );
}

function ContextDocsViewer({
  owner,
  repo,
  number,
  list,
}: {
  owner: string;
  repo: string;
  number: number;
  list: ContextDocsList;
}) {
  const [selectedFile, setSelectedFile] = useState<string | null>(
    list.files.length > 0 ? list.files[0].name : null
  );

  return (
    <div className="space-y-3">
      <p className="break-all font-mono text-xs text-muted-foreground">{list.dir}</p>

      {!list.exists || list.files.length === 0 ? (
        <p
          className="rounded-md border border-dashed p-6 text-center text-sm text-muted-foreground"
          role="status"
        >
          未生成 — context doc がまだ生成されていません。
        </p>
      ) : (
        <div className="flex gap-4 rounded-md border">
          {/* Left pane: file tree */}
          <nav className="w-48 shrink-0 border-r p-3" aria-label="Context doc files">
            <ul className="space-y-1">
              {list.files.map((f) => (
                <li key={f.name}>
                  <button
                    type="button"
                    onClick={() => setSelectedFile(f.name)}
                    className={[
                      "w-full rounded px-2 py-1 text-left text-xs font-mono",
                      selectedFile === f.name
                        ? "bg-primary/10 font-semibold text-primary"
                        : "hover:bg-muted/40",
                    ].join(" ")}
                  >
                    {f.name}
                  </button>
                </li>
              ))}
            </ul>
          </nav>

          {/* Right pane: file content */}
          <div className="min-w-0 flex-1 p-3">
            {selectedFile ? (
              <FileContent
                owner={owner}
                repo={repo}
                number={number}
                name={selectedFile}
              />
            ) : (
              <p className="text-sm text-muted-foreground">
                ファイルを選択してください。
              </p>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function FileContent({
  owner,
  repo,
  number,
  name,
}: {
  owner: string;
  repo: string;
  number: number;
  name: string;
}) {
  const query = useQuery({
    queryKey: ["context-doc-file", owner, repo, number, name],
    queryFn: () => getContextDocFile(owner, repo, number, name),
  });

  if (query.isPending) {
    return (
      <p className="text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }
  if (query.isError) {
    return (
      <p className="text-sm text-destructive">
        {query.error instanceof Error ? query.error.message : "Failed to load file."}
      </p>
    );
  }

  return (
    <pre className="overflow-auto whitespace-pre-wrap break-all text-xs leading-relaxed">
      {query.data.content}
    </pre>
  );
}
