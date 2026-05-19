import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter, Routes, Route, Navigate } from "react-router-dom";
import { Layout } from "@/components";
import {
  ChartsPage,
  HistoryRunDetailPage,
  IssueDetailPage,
  IssuesPage,
  MetricsListPage,
  MetricsDetailPage,
  RunLivePage,
  SystemLogPage,
  UnifiedRunsPage,
  WorktreesPage,
  NotFoundPage,
} from "@/pages";

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 1000 * 60 * 5,
      retry: 1,
    },
  },
});

function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <Routes>
          <Route path="/" element={<Layout />}>
            <Route index element={<MetricsListPage />} />
            <Route path="runs" element={<UnifiedRunsPage />} />
            {/* Legacy list URLs redirect to the unified Runs page (G4) */}
            <Route path="runs/live" element={<Navigate to="/runs" replace />} />
            <Route path="runs/live/:runId" element={<RunLivePage />} />
            <Route path="runs/history" element={<Navigate to="/runs" replace />} />
            <Route path="runs/history/:id" element={<HistoryRunDetailPage />} />
            <Route path="runs/:itemId" element={<MetricsDetailPage />} />
            <Route path="charts" element={<ChartsPage />} />
            <Route path="worktrees" element={<WorktreesPage />} />
            <Route path="issues" element={<IssuesPage />} />
            <Route path="issues/:owner/:repo/:number" element={<IssueDetailPage />} />
            <Route path="system-log" element={<SystemLogPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Route>
        </Routes>
      </BrowserRouter>
    </QueryClientProvider>
  );
}

export default App;
