import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { HistoryRunsPage } from "./HistoryRunsPage";

const API_BASE = "http://localhost:8080";

function renderPage(initial = "/runs/history") {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[initial]}>
        <Routes>
          <Route path="/runs/history" element={<HistoryRunsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("HistoryRunsPage", () => {
  it("renders h1 as 'Logs'", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({ data: [], meta: { total: 0, limit: 200, offset: 0 } })
      )
    );
    renderPage();
    await screen.findByRole("heading", { level: 1 });
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Logs");
  });

  it("renders history rows with kind badges and a 'View logs' link", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [
            {
              id: "PVTI_old-1778000000",
              kind: "flow",
              source: "symphony--feat-issue-9-abc123",
              started_at: "2026-05-01T00:00:00Z",
              ended_at: "2026-05-01T00:05:00Z",
              log_size_bytes: 4321,
              has_events: true,
            },
            {
              id: "rengotaku_symphony_42-1778000100",
              kind: "bot",
              source: "rengotaku/symphony#42",
              started_at: "2026-05-01T00:01:40Z",
              ended_at: "2026-05-01T00:02:00Z",
              log_size_bytes: 12,
              has_events: false,
            },
          ],
          meta: { total: 2, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    expect(await screen.findByText("PVTI_old-1778000000")).toBeInTheDocument();
    expect(screen.getByText("rengotaku_symphony_42-1778000100")).toBeInTheDocument();
    expect(screen.getByTitle(/implementation run/i)).toHaveTextContent("impl");
    expect(screen.getByTitle(/@symphony Q&A/i)).toHaveTextContent("QA");
    const links = screen.getAllByRole("link", { name: /View logs/i });
    expect(links[0]).toHaveAttribute("href", "/runs/history/PVTI_old-1778000000");
  });

  it("syncs the kind filter to the URL query and re-requests with kind=bot", async () => {
    let lastKind = "";
    server.use(
      http.get(`${API_BASE}/api/runs/history`, ({ request }) => {
        const url = new URL(request.url);
        lastKind = url.searchParams.get("kind") ?? "";
        return HttpResponse.json({
          data: [],
          meta: { total: 0, limit: 200, offset: 0 },
        });
      })
    );
    renderPage();
    const select = await screen.findByLabelText("Kind");
    await userEvent.selectOptions(select, "bot");
    await waitFor(() => expect(lastKind).toBe("bot"));
  });

  it("renders the empty state when no history rows match", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [],
          meta: { total: 0, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/該当する run はありません/i)).toBeInTheDocument()
    );
  });

  it("renders an error alert when the history list fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderPage();
    expect(await screen.findByText(/Failed to load history/i)).toBeInTheDocument();
  });

  it("shows attempt badge for rows with attempt >= 2, no badge for attempt=1", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [
            {
              id: "PVTI_abc_attempt-2-1778000100",
              item_id: "PVTI_abc",
              kind: "flow",
              source: "PVTI_abc",
              attempt: 2,
              started_at: "2026-05-01T00:01:40Z",
              ended_at: "2026-05-01T00:02:00Z",
              log_size_bytes: 100,
              has_events: false,
            },
            {
              id: "PVTI_abc-1778000000",
              item_id: "PVTI_abc",
              kind: "flow",
              source: "PVTI_abc",
              attempt: 1,
              started_at: "2026-05-01T00:00:00Z",
              ended_at: "2026-05-01T00:01:00Z",
              log_size_bytes: 50,
              has_events: false,
            },
          ],
          meta: { total: 2, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    // attempt=2 row shows badge with aria-label "attempt 2"
    const badge = await screen.findByLabelText("attempt 2");
    expect(badge).toBeInTheDocument();
    expect(badge).toHaveTextContent("2");
    // attempt=1 row has no badge
    expect(screen.queryByLabelText("attempt 1")).not.toBeInTheDocument();
  });

  it("sends group_by=item to the history API", async () => {
    let capturedGroupBy = "";
    server.use(
      http.get(`${API_BASE}/api/runs/history`, ({ request }) => {
        const url = new URL(request.url);
        capturedGroupBy = url.searchParams.get("group_by") ?? "";
        return HttpResponse.json({ data: [], meta: { total: 0, limit: 200, offset: 0 } });
      })
    );
    renderPage();
    await screen.findByRole("heading", { level: 1 });
    await waitFor(() => expect(capturedGroupBy).toBe("item"));
  });
});
