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
});
