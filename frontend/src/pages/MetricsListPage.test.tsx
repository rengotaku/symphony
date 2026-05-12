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
  it("renders metrics rows from /api/metrics", async () => {
    renderListPage();
    expect(await screen.findByText("#9")).toBeInTheDocument();
    expect(screen.getByText("#8")).toBeInTheDocument();
    expect(screen.getByText("12,345")).toBeInTheDocument();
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
