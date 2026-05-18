import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { IssueDetailPage } from "./IssueDetailPage";

const API_BASE = "http://localhost:8080";

function renderPage(path: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/issues/:owner/:repo/:number" element={<IssueDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("IssueDetailPage", () => {
  it("renders summary, worktrees, and events for the issue", async () => {
    renderPage("/issues/rengotaku/symphony/165");

    // Branch text only renders after the API resolves; awaiting it
    // guarantees the rest of the data has been hydrated before we
    // scope synchronous getByText assertions below.
    expect(await screen.findByText("feat/issue-165-abc")).toBeInTheDocument();
    expect(
      screen.getByText("https://github.com/rengotaku/symphony/issues/165")
    ).toBeInTheDocument();
    expect(screen.getByText("rengotaku/symphony#165")).toBeInTheDocument();
    expect(screen.getByText("bot.dispatch.replied")).toBeInTheDocument();
    expect(screen.getByText("bot.dispatch.received")).toBeInTheDocument();
  });

  it("shows the 404 error UI when the issue is not tracked", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "issue not tracked" } },
          { status: 404 }
        )
      )
    );
    renderPage("/issues/owner/repo/999");
    expect(await screen.findByText(/取得に失敗しました/i)).toBeInTheDocument();
  });
});
