import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter, Routes, Route, Navigate } from "react-router-dom";
import { Layout } from "@/components";
import {
  ChartsPage,
  ConfigPage,
  ContextDocPage,
  CrashLogPage,
  DetectionLogPage,
  DocsPage,
  HistoryRunDetailPage,
  IssueDetailPage,
  IssueEventsAllPage,
  IssuesPage,
  RunLivePage,
  SystemLogPage,
  UnifiedRunsPage,
  WorktreesPage,
  NotFoundPage,
  ProjectsPage,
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
            <Route index element={<Navigate to="/issues" replace />} />
            <Route path="runs" element={<UnifiedRunsPage />} />
            {/* Legacy list URLs redirect to the unified Runs page (G4) */}
            <Route path="runs/live" element={<Navigate to="/runs" replace />} />
            <Route path="runs/live/:runId" element={<RunLivePage />} />
            <Route path="runs/history" element={<Navigate to="/runs" replace />} />
            <Route path="runs/history/:id" element={<HistoryRunDetailPage />} />
            {/* /runs/:itemId was the item-unit aggregate page; redirects to Issues (#187 B plan) */}
            <Route path="runs/:itemId" element={<Navigate to="/issues" replace />} />
            <Route path="charts" element={<ChartsPage />} />
            <Route path="worktrees" element={<WorktreesPage />} />
            <Route path="issues" element={<IssuesPage />} />
            <Route path="issues/:owner/:repo/:number" element={<IssueDetailPage />} />
            <Route
              path="issues/:owner/:repo/:number/events"
              element={<IssueEventsAllPage />}
            />
            <Route
              path="issues/:owner/:repo/:number/context"
              element={<ContextDocPage />}
            />
            <Route path="system-log" element={<SystemLogPage />} />
            <Route path="crash-log" element={<CrashLogPage />} />
            <Route path="detection-log" element={<DetectionLogPage />} />
            <Route path="config" element={<ConfigPage />} />
            <Route path="projects" element={<ProjectsPage />} />
            <Route path="docs" element={<DocsPage />} />
            <Route path="docs/*" element={<DocsPage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Route>
        </Routes>
      </BrowserRouter>
    </QueryClientProvider>
  );
}

export default App;
