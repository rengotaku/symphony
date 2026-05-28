import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route, useLocation } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { ChartsPage } from "./ChartsPage";

const API_BASE = "http://localhost:8080";

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location-search">{location.search}</div>;
}

function renderChartsPage(initialEntries: string[] = ["/charts"]) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={initialEntries}>
        <LocationProbe />
        <Routes>
          <Route path="/charts" element={<ChartsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("ChartsPage", () => {
  it("renders the chart after a successful aggregate fetch", async () => {
    renderChartsPage();
    expect(await screen.findByTestId("token-chart")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Day", selected: true })).toBeInTheDocument();
  });

  it("syncs groupBy changes to the URL query", async () => {
    const user = userEvent.setup();
    renderChartsPage();
    await screen.findByTestId("token-chart");
    await user.click(screen.getByRole("tab", { name: "Model" }));
    await waitFor(() => {
      const search = screen.getByTestId("location-search").textContent ?? "";
      expect(search).toContain("groupBy=model");
    });
  });

  it("renders the composite chart for ?type=line without crashing", async () => {
    renderChartsPage(["/charts?type=line"]);
    expect(await screen.findByTestId("token-chart")).toBeInTheDocument();
  });

  it("renders the empty state when the aggregate response is empty", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics/aggregate`, () =>
        HttpResponse.json({
          data: [],
          meta: { groupBy: "day", from: "", to: "" },
        })
      )
    );
    renderChartsPage();
    expect(
      await screen.findByText(/No data for the selected period\./i)
    ).toBeInTheDocument();
  });

  it("shows error UI when the API responds with an error", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics/aggregate`, () =>
        HttpResponse.json({ error: { code: "BOOM", message: "kaboom" } }, { status: 500 })
      )
    );
    renderChartsPage();
    expect(await screen.findByText(/Failed to load aggregate/i)).toBeInTheDocument();
  });

  it("renders split charts when groupBy is model", async () => {
    const user = userEvent.setup();
    renderChartsPage();
    await screen.findByTestId("token-chart");
    await user.click(screen.getByRole("tab", { name: "Model" }));
    expect(await screen.findByTestId("token-chart-split")).toBeInTheDocument();
  });

  it("renders split charts when groupBy is repo", async () => {
    renderChartsPage(["/charts?groupBy=repo"]);
    expect(await screen.findByTestId("token-chart-split")).toBeInTheDocument();
  });

  it("renders rate limit and op breakdown in the GitHub API calls section", async () => {
    server.use(
      http.get(`${API_BASE}/api/sys-events/summary`, () =>
        HttpResponse.json({
          window: "7d",
          rate_limit: [
            {
              resource: "graphql",
              limit: 5000,
              remaining: 4523,
              reset_at: "2030-01-01T00:00:00Z",
              observed_at: "2026-05-19T10:22:00Z",
            },
          ],
          api_calls: [
            { op: "projects.FetchItems", count: 134, error_count: 0 },
            { op: "projects.UpdateStatus", count: 42, error_count: 1 },
          ],
        })
      )
    );

    renderChartsPage();
    await screen.findByTestId("github-api-breakdown");
    expect(screen.getByText("graphql")).toBeInTheDocument();
    expect(screen.getByText("projects.FetchItems")).toBeInTheDocument();
    expect(screen.getByText("projects.UpdateStatus")).toBeInTheDocument();
  });

  it("passes from/to of the selected preset to /api/sys-events/summary", async () => {
    const captured: { from?: string; to?: string }[] = [];
    server.use(
      http.get(`${API_BASE}/api/sys-events/summary`, ({ request }) => {
        const url = new URL(request.url);
        captured.push({
          from: url.searchParams.get("from") ?? undefined,
          to: url.searchParams.get("to") ?? undefined,
        });
        return HttpResponse.json({
          window: "7d",
          rate_limit: [],
          api_calls: [],
        });
      })
    );

    renderChartsPage();
    await screen.findByTestId("github-api-breakdown");
    await waitFor(() => {
      expect(captured.some((c) => Boolean(c.from) && Boolean(c.to))).toBe(true);
    });
  });

  it("shows error UI when the summary endpoint fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/sys-events/summary`, () =>
        HttpResponse.json(
          { error: { code: "QUERY_FAILED", message: "db" } },
          { status: 500 }
        )
      )
    );
    renderChartsPage();
    expect(await screen.findByText(/Failed to load rate limit/i)).toBeInTheDocument();
  });
});
