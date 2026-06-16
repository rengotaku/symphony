import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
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
import { getStatusFieldOptions, updateStatusDescriptions } from "@/api/projectsAdmin";
import type { UpdatedOptionRow } from "@/api/projectsAdmin";

const QUERY_KEY = ["projects", "status-field-options"];

export function ProjectsPage() {
  const queryClient = useQueryClient();
  const [result, setResult] = useState<UpdatedOptionRow[] | null>(null);

  const { data, isLoading, error } = useQuery({
    queryKey: QUERY_KEY,
    queryFn: getStatusFieldOptions,
  });

  const mutation = useMutation({
    mutationFn: updateStatusDescriptions,
    onSuccess: (res) => {
      setResult(res.options);
      void queryClient.invalidateQueries({ queryKey: QUERY_KEY });
    },
  });

  return (
    <div className="space-y-8">
      <h1 className="text-2xl font-bold">Projects</h1>

      <section className="space-y-4">
        <div className="flex items-center justify-between">
          <h2 className="text-lg font-semibold">Status field descriptions</h2>
          <Button
            onClick={() => mutation.mutate()}
            disabled={mutation.isPending || isLoading}
          >
            {mutation.isPending ? "Applying…" : "Apply canonical descriptions"}
          </Button>
        </div>

        {error && (
          <Alert variant="destructive">
            <AlertTitle>Error</AlertTitle>
            <AlertDescription>
              {error instanceof Error ? error.message : String(error)}
            </AlertDescription>
          </Alert>
        )}

        {mutation.error && (
          <Alert variant="destructive">
            <AlertTitle>Update failed</AlertTitle>
            <AlertDescription>
              {mutation.error instanceof Error
                ? mutation.error.message
                : String(mutation.error)}
            </AlertDescription>
          </Alert>
        )}

        {/* Current descriptions */}
        {data && !result && (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-32">Option</TableHead>
                <TableHead>Current description</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {data.options.map((opt) => (
                <TableRow key={opt.id}>
                  <TableCell className="font-medium">{opt.name}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {opt.description || <span className="italic">（未設定）</span>}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}

        {/* After apply: before/after diff */}
        {result && (
          <>
            <Alert>
              <AlertTitle>適用完了</AlertTitle>
              <AlertDescription>
                {result.filter((r) => r.changed).length} option を更新しました。
              </AlertDescription>
            </Alert>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-32">Option</TableHead>
                  <TableHead>Before</TableHead>
                  <TableHead>After</TableHead>
                  <TableHead className="w-20">変更</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {result.map((row) => (
                  <TableRow key={row.name}>
                    <TableCell className="font-medium">{row.name}</TableCell>
                    <TableCell className="text-muted-foreground text-sm">
                      {row.skipped ? (
                        <span className="italic">（スキップ）</span>
                      ) : (
                        row.before || <span className="italic">（未設定）</span>
                      )}
                    </TableCell>
                    <TableCell className="text-sm">
                      {row.skipped ? "—" : row.after}
                    </TableCell>
                    <TableCell>
                      {row.skipped ? "—" : row.changed ? "✅" : "変更なし"}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <Button variant="outline" onClick={() => setResult(null)}>
              リセット
            </Button>
          </>
        )}
      </section>
    </div>
  );
}
