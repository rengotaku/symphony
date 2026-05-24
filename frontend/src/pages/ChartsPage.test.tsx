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
});
