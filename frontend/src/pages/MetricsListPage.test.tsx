import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route, useLocation } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render } from "@testing-library/react";
import { screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { MetricsListPage } from "./MetricsListPage";

const API_BASE = "http://localhost:8080";

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location-search">{location.search}</div>;
}

function renderListPage(initialEntries: string[] = ["/"]) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={initialEntries}>
        <LocationProbe />
        <Routes>
          <Route path="/" element={<MetricsListPage />} />
          <Route path="/runs/:itemId" element={<div>detail</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("MetricsListPage", () => {
  it("renders h1 as 'History runs'", async () => {
    renderListPage();
    await screen.findByText("#9");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("History runs");
  });

  it("renders metrics rows from /api/metrics", async () => {
    renderListPage();
    expect(await screen.findByText("#9")).toBeInTheDocument();
    expect(screen.getByText("#8")).toBeInTheDocument();
    expect(screen.getByText("12,345")).toBeInTheDocument();
  });

  it("renders Worktree column with path suffix", async () => {
    renderListPage();
    await screen.findByText("#9");
    expect(screen.getByText("symphony--feat-issue-9-abc123")).toBeInTheDocument();
  });

  it("shows Live badge on rows matching active runs", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({
          data: [
            {
              run_id: "PVTI_1-1778000000",
              item_id: "PVTI_1",
              kind: "flow",
              started_at: "2026-05-12T10:00:00Z",
              log_file: "/tmp/PVTI_1-1778000000.log",
              log_modified_at: "2026-05-12T10:05:00Z",
            },
          ],
        })
      )
    );
    renderListPage();
    const badge = await screen.findByRole("link", { name: /Live →/i });
    expect(badge).toHaveAttribute("href", "/runs/live/PVTI_1-1778000000");
  });

  it("does not show Live badge when no active runs match", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs`, () =>
        HttpResponse.json({ data: [] })
      )
    );
    renderListPage();
    await screen.findByText("#9");
    expect(screen.queryByRole("link", { name: /Live →/i })).not.toBeInTheDocument();
  });

  it("shows empty state when no rows are returned", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics`, () =>
        HttpResponse.json({
          data: [],
          meta: { total: 0, limit: 50, offset: 0 },
        })
      )
    );
    renderListPage();
    expect(await screen.findByText("No metrics found.")).toBeInTheDocument();
  });

  it("shows error state when the API fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics`, () =>
        HttpResponse.json(
          { error: { code: "BOOM", message: "kaboom" } },
          { status: 500 }
        )
      )
    );
    renderListPage();
    expect(await screen.findByText(/Failed to load metrics/i)).toBeInTheDocument();
  });

  it("syncs filter changes to URL query", async () => {
    const user = userEvent.setup();
    renderListPage();
    await screen.findByText("#9");
    const repoSelect = screen.getByLabelText("Repo");
    await user.selectOptions(repoSelect, "rengotaku/symphony");
    await waitFor(() => {
      const search = screen.getByTestId("location-search").textContent ?? "";
      expect(search).toContain("repo=rengotaku");
    });
  });
});
