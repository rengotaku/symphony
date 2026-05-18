import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { IssuesPage } from "./IssuesPage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/issues"]}>
        <Routes>
          <Route path="/issues" element={<IssuesPage />} />
          <Route
            path="/issues/:owner/:repo/:number"
            element={<div>detail placeholder</div>}
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("IssuesPage", () => {
  it("renders issue rows from /api/issues", async () => {
    renderPage();
    expect(await screen.findByText("rengotaku/symphony#165")).toBeInTheDocument();
    expect(screen.getByText("in_progress")).toBeInTheDocument();
  });

  it("links to the detail page using owner/repo/number", async () => {
    renderPage();
    const row = (await screen.findByText("rengotaku/symphony#165")).closest("tr");
    expect(row).not.toBeNull();
    const link = (row as HTMLElement).querySelector("a");
    expect(link?.getAttribute("href")).toBe("/issues/rengotaku/symphony/165");
  });

  it("renders the empty state when no issues exist", async () => {
    server.use(http.get(`${API_BASE}/api/issues`, () => HttpResponse.json({ data: [] })));
    renderPage();
    await waitFor(() =>
      expect(
        screen.getByText(/Symphony が反応した issue がありません/i)
      ).toBeInTheDocument()
    );
  });

  it("shows the error UI when the API fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues`, () =>
        HttpResponse.json(
          { error: { code: "LIST_FAILED", message: "boom" } },
          { status: 500 }
        )
      )
    );
    renderPage();
    expect(await screen.findByText(/Issues 取得に失敗しました/i)).toBeInTheDocument();
  });
});
