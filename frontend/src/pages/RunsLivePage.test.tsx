import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { RunsLivePage } from "./RunsLivePage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/runs/live"]}>
        <Routes>
          <Route path="/runs/live" element={<RunsLivePage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("RunsLivePage", () => {
  it("renders active runs in a table with a link to the detail page", async () => {
    renderPage();
    expect(await screen.findByText("PVTI_abc-1778444770")).toBeInTheDocument();
    const link = screen.getByRole("link", { name: /Live/i });
    expect(link).toHaveAttribute("href", "/runs/live/PVTI_abc-1778444770");
  });

  it("renders a kind badge so bot Q&A runs and coding flow runs are visually distinct (#74)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "rengotaku_symphony_42-1778444770",
              item_id: "rengotaku_symphony_42",
              kind: "bot",
              started_at: "2026-05-13T07:26:10Z",
              log_file:
                "/home/u/.config/symphony/logs/bot/rengotaku_symphony_42-1778444770.log",
              log_modified_at: "2026-05-13T07:29:40Z",
            },
            {
              run_id: "PVTI_abc-1778444770",
              item_id: "PVTI_abc",
              kind: "flow",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_abc-1778444770.log",
              log_modified_at: "2026-05-13T07:29:00Z",
            },
          ],
        })
      )
    );
    renderPage();
    expect(await screen.findByText("QA")).toBeInTheDocument();
    expect(await screen.findByText("impl")).toBeInTheDocument();
  });

  it("defaults missing kind to flow so legacy daemons keep rendering (#74 backcompat)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_legacy-1778444770",
              item_id: "PVTI_legacy",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_legacy-1778444770.log",
              log_modified_at: "2026-05-13T07:29:00Z",
            },
          ],
        })
      )
    );
    renderPage();
    expect(await screen.findByText("PVTI_legacy-1778444770")).toBeInTheDocument();
    expect(await screen.findByText("impl")).toBeInTheDocument();
  });

  it("renders the empty state when /api/runs returns no data", async () => {
    server.use(http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })));
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/現在 active な run はありません/i)).toBeInTheDocument()
    );
  });

  it("renders an error alert when /api/runs fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderPage();
    expect(await screen.findByText(/Failed to load active runs/i)).toBeInTheDocument();
  });

  it("shows attempt badge for retried runs (attempt >= 2)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_abc_attempt-2-1778444770",
              item_id: "PVTI_abc",
              kind: "flow",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_abc_attempt-2-1778444770.log",
              log_modified_at: "2026-05-13T07:29:40Z",
              attempt: 2,
            },
          ],
        })
      )
    );
    renderPage();
    const badge = await screen.findByLabelText("attempt 2");
    expect(badge).toBeInTheDocument();
    expect(badge).toHaveTextContent("attempt 2");
  });

  it("does not show attempt badge for attempt=1 (first run)", async () => {
    renderPage();
    await screen.findByText("PVTI_abc-1778444770");
    expect(screen.queryByLabelText(/attempt \d/i)).not.toBeInTheDocument();
  });
});
