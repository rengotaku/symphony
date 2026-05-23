import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { mockContextDocsList, mockContextDocContents } from "@/test/mocks/handlers";
import { ContextDocPage } from "./ContextDocPage";

const API_BASE = "http://localhost:8080";

function renderPage(path: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route
            path="/issues/:owner/:repo/:number/context"
            element={<ContextDocPage />}
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("ContextDocPage", () => {
  it("renders breadcrumb with issue link", async () => {
    renderPage("/issues/rengotaku/symphony/165/context");

    expect(await screen.findByText("_index.md")).toBeInTheDocument();
    // Breadcrumb link back to issue detail page
    const detailLink = screen.getByRole("link", { name: "rengotaku/symphony#165" });
    expect(detailLink).toHaveAttribute("href", "/issues/rengotaku/symphony/165");
  });

  it("shows file list in left pane", async () => {
    renderPage("/issues/rengotaku/symphony/165/context");

    expect(await screen.findByText("_index.md")).toBeInTheDocument();
    expect(screen.getByText("166.md")).toBeInTheDocument();
  });

  it("shows context dir path", async () => {
    renderPage("/issues/rengotaku/symphony/165/context");

    expect(
      await screen.findByText(mockContextDocsList.dir)
    ).toBeInTheDocument();
  });

  it("loads and shows file content when a file is clicked", async () => {
    renderPage("/issues/rengotaku/symphony/165/context");

    const fileItem = await screen.findByText("_index.md");
    await userEvent.click(fileItem);

    // Use regex to avoid testing-library's whitespace normalization on <pre>
    expect(await screen.findByText(/# Parent Issue #165/)).toBeInTheDocument();
    expect(screen.getByText(/Some goal text here/)).toBeInTheDocument();
  });

  it("switches content when another file is clicked", async () => {
    renderPage("/issues/rengotaku/symphony/165/context");

    await screen.findByText("_index.md");
    await userEvent.click(screen.getByText("166.md"));

    // Use regex to avoid testing-library's whitespace normalization on <pre>
    expect(await screen.findByText(/# Sub Issue #166/)).toBeInTheDocument();
    expect(screen.getByText(/In progress/)).toBeInTheDocument();
  });

  it("shows 未生成 when context docs directory does not exist", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues/:owner/:repo/:number/context`, () =>
        HttpResponse.json({
          dir: "/home/user/.symphony/context/rengotaku/symphony/999",
          exists: false,
          files: [],
        })
      )
    );
    renderPage("/issues/rengotaku/symphony/999/context");

    expect(await screen.findByText(/未生成/)).toBeInTheDocument();
  });

  it("shows error UI on fetch failure", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues/:owner/:repo/:number/context`, () =>
        HttpResponse.json(
          { error: { code: "INTERNAL", message: "oops" } },
          { status: 500 }
        )
      )
    );
    renderPage("/issues/rengotaku/symphony/165/context");

    expect(await screen.findByText(/取得に失敗しました/i)).toBeInTheDocument();
  });
});
