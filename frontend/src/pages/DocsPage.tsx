import { useState } from "react";
import { useParams, useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import rehypeHighlight from "rehype-highlight";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { listDocs, getDocFile } from "@/api/docs";
import type { DocsTree, DocsTreeNode } from "@/schemas/docs";

export function DocsPage() {
  const params = useParams<{ "*": string }>();
  const filePath = params["*"] ?? "";
  const navigate = useNavigate();

  const listQuery = useQuery<DocsTree>({
    queryKey: ["docs-tree"],
    queryFn: listDocs,
  });

  const breadcrumbParts = filePath ? filePath.split("/") : [];

  if (listQuery.isError) {
    return (
      <Alert variant="destructive">
        <AlertTitle>取得に失敗しました</AlertTitle>
        <AlertDescription className="flex items-center justify-between gap-3">
          <span className="break-all">
            {listQuery.error instanceof Error ? listQuery.error.message : "Unknown error"}
          </span>
          <Button size="sm" variant="outline" onClick={() => listQuery.refetch()}>
            Retry
          </Button>
        </AlertDescription>
      </Alert>
    );
  }

  if (listQuery.isPending) {
    return (
      <p className="text-sm text-muted-foreground" role="status">
        Loading…
      </p>
    );
  }

  return (
    <div className="space-y-4">
      <nav
        aria-label="breadcrumb"
        className="flex items-center gap-1 font-mono text-xs text-muted-foreground"
      >
        <span>docs</span>
        {breadcrumbParts.map((part, i) => (
          <span key={i} className="flex items-center gap-1">
            <span>/</span>
            <span
              className={
                i === breadcrumbParts.length - 1 ? "font-semibold text-foreground" : ""
              }
            >
              {part}
            </span>
          </span>
        ))}
      </nav>

      <div className="flex rounded-md border" style={{ minHeight: "60vh" }}>
        <nav className="w-64 shrink-0 border-r p-3" aria-label="Docs file tree">
          <TreeView
            nodes={listQuery.data.nodes}
            selectedPath={filePath}
            onSelect={(path) => {
              const encoded = path.split("/").map(encodeURIComponent).join("/");
              navigate(`/docs/${encoded}`);
            }}
          />
        </nav>

        <div className="flex-1 p-4">
          {filePath ? (
            <FileContent path={filePath} />
          ) : (
            <p className="text-sm text-muted-foreground">
              ← 左のツリーからファイルを選択してください
            </p>
          )}
        </div>
      </div>
    </div>
  );
}

function TreeView({
  nodes,
  selectedPath,
  onSelect,
}: {
  nodes: DocsTreeNode[];
  selectedPath: string;
  onSelect: (path: string) => void;
}) {
  const [closedFolders, setClosedFolders] = useState<Set<string>>(new Set());

  const toggleFolder = (path: string) => {
    setClosedFolders((prev) => {
      const next = new Set(prev);
      if (next.has(path)) {
        next.delete(path);
      } else {
        next.add(path);
      }
      return next;
    });
  };

  return (
    <ul className="space-y-0.5">
      {nodes.map((node) => (
        <TreeNode
          key={node.path}
          node={node}
          selectedPath={selectedPath}
          onSelect={onSelect}
          closedFolders={closedFolders}
          onToggle={toggleFolder}
        />
      ))}
    </ul>
  );
}

function TreeNode({
  node,
  selectedPath,
  onSelect,
  closedFolders,
  onToggle,
}: {
  node: DocsTreeNode;
  selectedPath: string;
  onSelect: (path: string) => void;
  closedFolders: Set<string>;
  onToggle: (path: string) => void;
}) {
  if (node.type === "file") {
    return (
      <li>
        <button
          type="button"
          onClick={() => onSelect(node.path)}
          className={[
            "w-full rounded px-2 py-1 text-left font-mono text-xs",
            selectedPath === node.path
              ? "bg-primary/10 font-semibold text-primary"
              : "hover:bg-muted/40",
          ].join(" ")}
        >
          {node.name}
        </button>
      </li>
    );
  }

  const isOpen = !closedFolders.has(node.path);

  return (
    <li>
      <button
        type="button"
        onClick={() => onToggle(node.path)}
        className="flex w-full items-center gap-1 rounded px-2 py-1 text-left font-mono text-xs hover:bg-muted/40"
      >
        <span aria-hidden="true">{isOpen ? "▼" : "▶"}</span>
        <span>{node.name}</span>
      </button>
      {isOpen && (
        <ul className="ml-3 space-y-0.5">
          {node.children.map((child) => (
            <TreeNode
              key={child.path}
              node={child}
              selectedPath={selectedPath}
              onSelect={onSelect}
              closedFolders={closedFolders}
              onToggle={onToggle}
            />
          ))}
        </ul>
      )}
    </li>
  );
}

function FileContent({ path }: { path: string }) {
  const query = useQuery({
    queryKey: ["docs-file", path],
    queryFn: () => getDocFile(path),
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
    );
  }

  return (
    <div className="prose prose-sm max-w-none">
      <ReactMarkdown remarkPlugins={[remarkGfm]} rehypePlugins={[rehypeHighlight]}>
        {query.data.content}
      </ReactMarkdown>
    </div>
  );
}
