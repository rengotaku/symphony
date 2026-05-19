import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { SystemLogPage } from "./SystemLogPage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/system-log"]}>
        <Routes>
          <Route path="/system-log" element={<SystemLogPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("SystemLogPage", () => {
  it("renders event rows from /api/sys-events", async () => {
    renderPage();
    expect(await screen.findByText("projects.UpdateStatus")).toBeInTheDocument();
    expect(screen.getByText("ok")).toBeInTheDocument();
  });

  it("renders the empty state when there are no events", async () => {
    server.use(
      http.get(`${API_BASE}/api/sys-events`, () =>
        HttpResponse.json({ data: [], total: 0 })
      )
    );
    renderPage();
    await waitFor(() =>
      expect(
        screen.getByText(/システムログがありません/i)
      ).toBeInTheDocument()
    );
  });

  it("shows the error UI when the API fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/sys-events`, () =>
        HttpResponse.json(
          { error: { code: "QUERY_FAILED", message: "db error" } },
          { status: 500 }
        )
      )
    );
    renderPage();
    expect(
      await screen.findByText(/System Log の取得に失敗しました/i)
    ).toBeInTheDocument();
  });

  it("shows target repo and number when present", async () => {
    renderPage();
    expect(await screen.findByText("owner/repo#42")).toBeInTheDocument();
  });

  it("shows total count", async () => {
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/全 2 件中 2 件を表示/)).toBeInTheDocument()
    );
  });
});
