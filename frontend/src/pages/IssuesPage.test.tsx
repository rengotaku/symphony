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
    expect(screen.getByText("In progress")).toBeInTheDocument();
  });

  it("links to the detail page using owner/repo/number", async () => {
    renderPage();
    const detailLink = await screen.findByRole("link", { name: "詳細" });
    expect(detailLink.getAttribute("href")).toBe("/issues/rengotaku/symphony/165");
  });

  it("renders the empty state when no issues exist", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues`, () =>
        HttpResponse.json({ data: [], meta: { total: 0, page: 1, limit: 20 } })
      )
    );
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
