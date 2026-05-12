import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { MetricsDetailPage } from "./MetricsDetailPage";

const API_BASE = "http://localhost:8080";

function renderDetail(itemId: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/runs/${itemId}`]}>
        <Routes>
          <Route path="/runs/:itemId" element={<MetricsDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("MetricsDetailPage", () => {
  it("renders metric detail fields", async () => {
    renderDetail("PVTI_1");
    expect(await screen.findByText("PVTI_1")).toBeInTheDocument();
    expect(screen.getByText("rengotaku/symphony")).toBeInTheDocument();
    expect(screen.getByText("12,345")).toBeInTheDocument();
    expect(
      screen.getByText(/~\/\.config\/symphony\/logs\/PVTI_1\.log/)
    ).toBeInTheDocument();
  });

  it("shows the error state on 404", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics/:itemId`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "metric not found" } },
          { status: 404 }
        )
      )
    );
    renderDetail("missing");
    expect(await screen.findByText(/Failed to load metric/i)).toBeInTheDocument();
  });
});
