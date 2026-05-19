import { describe, it, expect, beforeEach } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route, Navigate } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { UnifiedRunsPage } from "./UnifiedRunsPage";

const API_BASE = "http://localhost:8080";

const mockHistoryRun = {
  id: "PVTI_old-1778000000",
  item_id: "PVTI_old",
  kind: "flow",
  source: "symphony--feat-issue-9-abc123",
  attempt: 1,
  started_at: "2026-05-01T00:00:00Z",
  ended_at: "2026-05-01T00:05:00Z",
  log_size_bytes: 4321,
  has_events: true,
};

function renderPage(initial = "/runs") {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[initial]}>
        <Routes>
          <Route path="/runs" element={<UnifiedRunsPage />} />
          {/* Redirect routes for testing G4 */}
          <Route path="/runs/live" element={<Navigate to="/runs" replace />} />
          <Route path="/runs/history" element={<Navigate to="/runs" replace />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

// Set up a default empty history handler before each test so unrelated tests
// don't get an unhandled-request error from the history endpoint.
beforeEach(() => {
  server.use(
    http.get(`${API_BASE}/api/runs/history`, () =>
      HttpResponse.json({ data: [], meta: { total: 0, limit: 200, offset: 0 } })
    )
  );
});

describe("UnifiedRunsPage", () => {
  // ─── G1: unified table ────────────────────────────────────────────────────

  it("renders the page heading as 'Runs'", async () => {
    renderPage();
    expect(await screen.findByRole("heading", { level: 1 })).toHaveTextContent("Runs");
  });

  it("renders active run from /api/runs in the table (G1)", async () => {
    renderPage();
    expect(await screen.findByText("PVTI_abc-1778444770")).toBeInTheDocument();
  });

  it("renders history run from /api/runs/history in the table (G1)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    expect(await screen.findByText("PVTI_old-1778000000")).toBeInTheDocument();
  });

  it("renders both active and history runs in the same table (G1)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    expect(await screen.findByText("PVTI_abc-1778444770")).toBeInTheDocument();
    expect(await screen.findByText("PVTI_old-1778000000")).toBeInTheDocument();
  });

  it("renders a kind badge (impl/QA) for each row (G1)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_abc-1778444770",
              item_id: "PVTI_abc",
              kind: "flow",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_abc-1778444770.log",
              log_modified_at: "2026-05-13T07:29:40Z",
            },
            {
              run_id: "bot-run-1778444770",
              item_id: "rengotaku_symphony_42",
              kind: "bot",
              started_at: "2026-05-13T07:25:00Z",
              log_file: "/home/u/.config/symphony/logs/bot/bot-run.log",
              log_modified_at: "2026-05-13T07:28:00Z",
            },
          ],
        })
      )
    );
    renderPage();
    expect(await screen.findByText("impl")).toBeInTheDocument();
    expect(screen.getByText("QA")).toBeInTheDocument();
  });

  // ─── G2: click routing ────────────────────────────────────────────────────

  it("active run action link goes to /runs/live/:id (G2)", async () => {
    renderPage();
    const link = await screen.findByRole("link", { name: /Live/i });
    expect(link).toHaveAttribute("href", "/runs/live/PVTI_abc-1778444770");
  });

  it("completed run action link goes to /runs/history/:id (G2)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })),
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    const link = await screen.findByRole("link", { name: /View logs/i });
    expect(link).toHaveAttribute("href", "/runs/history/PVTI_old-1778000000");
  });

  // ─── G3: active → completed continuity ───────────────────────────────────

  it("when same run_id is in both active and history, active (In progress) wins (G3)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_old-1778000000",
              item_id: "PVTI_old",
              kind: "flow",
              started_at: "2026-05-01T00:00:00Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_old-1778000000.log",
              log_modified_at: "2026-05-01T00:04:00Z",
            },
          ],
        })
      ),
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    // Only one row with this ID
    const idCells = await screen.findAllByText("PVTI_old-1778000000");
    expect(idCells).toHaveLength(1);
    // The action link should be the live link (active wins)
    expect(screen.getByRole("link", { name: /Live/i })).toHaveAttribute(
      "href",
      "/runs/live/PVTI_old-1778000000"
    );
  });

  it("row persists when run moves from active to history (completed still shows) (G3)", async () => {
    // Simulate post-transition state: active is empty, history has the run
    server.use(
      http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })),
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    // Run is still visible as completed
    expect(await screen.findByText("PVTI_old-1778000000")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /View logs/i })).toBeInTheDocument();
  });

  // ─── G4: redirects ────────────────────────────────────────────────────────

  it("/runs/live redirects to /runs and shows the unified page (G4)", async () => {
    renderPage("/runs/live");
    expect(await screen.findByRole("heading", { level: 1 })).toHaveTextContent("Runs");
  });

  it("/runs/history redirects to /runs and shows the unified page (G4)", async () => {
    renderPage("/runs/history");
    expect(await screen.findByRole("heading", { level: 1 })).toHaveTextContent("Runs");
  });

  // ─── Filters ──────────────────────────────────────────────────────────────

  it("kind filter: selecting 'bot' shows only bot runs", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "flow-run-111",
              item_id: "PVTI_flow",
              kind: "flow",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/flow-run-111.log",
              log_modified_at: "2026-05-13T07:29:40Z",
            },
            {
              run_id: "bot-run-222",
              item_id: "rengotaku_symphony_42",
              kind: "bot",
              started_at: "2026-05-13T07:25:00Z",
              log_file: "/home/u/.config/symphony/logs/bot/bot-run-222.log",
              log_modified_at: "2026-05-13T07:28:00Z",
            },
          ],
        })
      )
    );
    renderPage();
    await screen.findByText("flow-run-111");
    const select = screen.getByLabelText("Kind");
    await userEvent.selectOptions(select, "bot");
    await waitFor(() => {
      expect(screen.queryByText("flow-run-111")).not.toBeInTheDocument();
    });
    expect(screen.getByText("bot-run-222")).toBeInTheDocument();
  });

  it("status filter: selecting 'Active' hides completed runs", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    // Both are shown initially
    await screen.findByText("PVTI_abc-1778444770");
    await screen.findByText("PVTI_old-1778000000");

    const select = screen.getByLabelText("Status");
    await userEvent.selectOptions(select, "active");
    await waitFor(() => {
      expect(screen.queryByText("PVTI_old-1778000000")).not.toBeInTheDocument();
    });
    expect(screen.getByText("PVTI_abc-1778444770")).toBeInTheDocument();
  });

  it("status filter: selecting 'Completed' hides active runs", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [mockHistoryRun],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    await screen.findByText("PVTI_abc-1778444770");

    const select = screen.getByLabelText("Status");
    await userEvent.selectOptions(select, "completed");
    await waitFor(() => {
      expect(screen.queryByText("PVTI_abc-1778444770")).not.toBeInTheDocument();
    });
    expect(screen.getByText("PVTI_old-1778000000")).toBeInTheDocument();
  });

  // ─── Empty / Error states ─────────────────────────────────────────────────

  it("renders empty state when both APIs return no data", async () => {
    server.use(http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })));
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/該当する run はありません/i)).toBeInTheDocument()
    );
  });

  it("renders error alert when /api/runs fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderPage();
    expect(await screen.findByText(/Failed to load active runs/i)).toBeInTheDocument();
  });

  it("renders error alert when /api/runs/history fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderPage();
    expect(await screen.findByText(/Failed to load history/i)).toBeInTheDocument();
  });

  it("still shows active runs even when history API fails (partial fallback)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderPage();
    // Active runs still render
    expect(await screen.findByText("PVTI_abc-1778444770")).toBeInTheDocument();
  });

  // ─── Attempt badge ─────────────────────────────────────────────────────────

  it("shows attempt badge for retried active runs (attempt >= 2)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_abc_attempt-2-111",
              item_id: "PVTI_abc",
              kind: "flow",
              started_at: "2026-05-13T07:26:10Z",
              log_file: "/home/u/.config/symphony/logs/PVTI_abc_attempt-2-111.log",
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
  });

  it("shows attempt badge for retried history runs (attempt >= 2)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })),
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [
            {
              id: "PVTI_abc_attempt-2-111",
              item_id: "PVTI_abc",
              kind: "flow",
              source: "PVTI_abc",
              attempt: 2,
              started_at: "2026-05-01T00:01:40Z",
              ended_at: "2026-05-01T00:02:00Z",
              log_size_bytes: 100,
              has_events: false,
            },
          ],
          meta: { total: 1, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    const badge = await screen.findByLabelText("attempt 2");
    expect(badge).toBeInTheDocument();
  });

  it("defaults missing kind to flow for legacy daemons", async () => {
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

  // ─── Sort order ───────────────────────────────────────────────────────────

  it("sorts runs by updated_at DESC — most recently updated appears first", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: [] })),
      http.get(`${API_BASE}/api/runs/history`, () =>
        HttpResponse.json({
          data: [
            {
              id: "run-older-1778000100",
              item_id: "PVTI_older",
              kind: "flow",
              source: "PVTI_older",
              attempt: 1,
              started_at: "2026-05-01T00:00:00Z",
              ended_at: "2026-05-01T00:10:00Z",
              log_size_bytes: 100,
              has_events: false,
            },
            {
              id: "run-newer-1778000200",
              item_id: "PVTI_newer",
              kind: "flow",
              source: "PVTI_newer",
              attempt: 1,
              started_at: "2026-05-01T00:05:00Z",
              ended_at: "2026-05-01T00:20:00Z",
              log_size_bytes: 200,
              has_events: false,
            },
          ],
          meta: { total: 2, limit: 200, offset: 0 },
        })
      )
    );
    renderPage();
    const cells = await screen.findAllByRole("cell");
    const ids = cells.map((c) => c.textContent ?? "").filter((t) => t.startsWith("run-"));
    // run-newer has ended_at=00:20, run-older has ended_at=00:10 → newer comes first
    expect(ids[0]).toBe("run-newer-1778000200");
    expect(ids[1]).toBe("run-older-1778000100");
  });
});
