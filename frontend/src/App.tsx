import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter, Routes, Route } from "react-router-dom";
import { Layout } from "@/components";
import {
  ChartsPage,
  HistoryRunDetailPage,
  HistoryRunsPage,
  IssueDetailPage,
  IssuesPage,
  MetricsListPage,
  MetricsDetailPage,
  RunLivePage,
  RunsLivePage,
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
            <Route path="runs/live" element={<RunsLivePage />} />
            <Route path="runs/live/:runId" element={<RunLivePage />} />
            <Route path="runs/history" element={<HistoryRunsPage />} />
            <Route path="runs/history/:id" element={<HistoryRunDetailPage />} />
            <Route path="runs/:itemId" element={<MetricsDetailPage />} />
            <Route path="charts" element={<ChartsPage />} />
            <Route path="worktrees" element={<WorktreesPage />} />
            <Route path="issues" element={<IssuesPage />} />
            <Route path="issues/:owner/:repo/:number" element={<IssueDetailPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Route>
        </Routes>
      </BrowserRouter>
    </QueryClientProvider>
  );
}

export default App;
