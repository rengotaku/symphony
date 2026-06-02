import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";
import { within, waitFor } from "@testing-library/react";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { mockDocsTree } from "@/test/mocks/handlers";
import { DocsPage } from "./DocsPage";

const API_BASE = "http://localhost:8080";

function renderPage(path: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/docs" element={<DocsPage />} />
          <Route path="/docs/*" element={<DocsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("DocsPage", () => {
  it("renders tree from API response (folder first, then files)", async () => {
    renderPage("/docs");

    const treeNav = await screen.findByRole("navigation", { name: "Docs file tree" });
    expect(within(treeNav).getByText("runbook")).toBeInTheDocument();
    expect(within(treeNav).getByText("persistence-backup.md")).toBeInTheDocument();
    expect(within(treeNav).getByText("overview.md")).toBeInTheDocument();

    const items = treeNav.querySelectorAll("li");
    const texts = Array.from(items).map((el) => el.textContent ?? "");
    const runbookIdx = texts.findIndex((t) => t.includes("runbook"));
    const overviewIdx = texts.findIndex((t) => t === "overview.md");
    expect(runbookIdx).toBeLessThan(overviewIdx);
  });

  it("shows empty state message on /docs direct access", async () => {
    renderPage("/docs");

    expect(
      await screen.findByText("← 左のツリーからファイルを選択してください")
    ).toBeInTheDocument();
  });

  it("toggles folder accordion open and closed", async () => {
    renderPage("/docs");

    const treeNav = await screen.findByRole("navigation", { name: "Docs file tree" });
    expect(within(treeNav).getByText("persistence-backup.md")).toBeInTheDocument();

    const folderBtn = within(treeNav).getByText("runbook").closest("button")!;
    await userEvent.click(folderBtn);
    expect(within(treeNav).queryByText("persistence-backup.md")).not.toBeInTheDocument();

    await userEvent.click(folderBtn);
    expect(within(treeNav).getByText("persistence-backup.md")).toBeInTheDocument();
  });

  it("navigates and renders markdown in right pane when a file is clicked", async () => {
    renderPage("/docs");

    const treeNav = await screen.findByRole("navigation", { name: "Docs file tree" });
    await userEvent.click(within(treeNav).getByRole("button", { name: "overview.md" }));

    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(screen.getByText("This is the overview document.")).toBeInTheDocument();
  });

  it("renders markdown for nested file when clicked", async () => {
    renderPage("/docs");

    const treeNav = await screen.findByRole("navigation", { name: "Docs file tree" });
    await userEvent.click(
      within(treeNav).getByRole("button", { name: "persistence-backup.md" })
    );

    expect(
      await screen.findByRole("heading", { name: "Persistence Backup" })
    ).toBeInTheDocument();
  });

  it("shows breadcrumb reflecting selected file path", async () => {
    renderPage("/docs/overview.md");

    await screen.findByRole("navigation", { name: "Docs file tree" });
    const crumb = screen.getByRole("navigation", { name: "breadcrumb" });
    expect(within(crumb).getByText("docs")).toBeInTheDocument();
    expect(within(crumb).getByText("overview.md")).toBeInTheDocument();
  });

  it("shows breadcrumb with directory for nested file", async () => {
    renderPage("/docs/runbook/persistence-backup.md");

    await screen.findByRole("navigation", { name: "Docs file tree" });
    const crumb = screen.getByRole("navigation", { name: "breadcrumb" });
    expect(within(crumb).getByText("docs")).toBeInTheDocument();
    expect(within(crumb).getByText("runbook")).toBeInTheDocument();
    expect(within(crumb).getByText("persistence-backup.md")).toBeInTheDocument();
  });

  it("shows Alert with Retry button when listDocs fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/docs`, () =>
        HttpResponse.json(
          { error: { code: "INTERNAL", message: "server error" } },
          { status: 500 }
        )
      )
    );
    renderPage("/docs");

    expect(await screen.findByText("取得に失敗しました")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it("shows Alert with Retry button when getDocFile fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/docs/file`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "file not found" } },
          { status: 404 }
        )
      )
    );
    renderPage("/docs/overview.md");

    await screen.findByRole("navigation", { name: "Docs file tree" });

    expect(await screen.findByText("取得に失敗しました")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });

  it("retries listDocs fetch when Retry button is clicked", async () => {
    server.use(
      http.get(`${API_BASE}/api/docs`, () =>
        HttpResponse.json(
          { error: { code: "INTERNAL", message: "oops" } },
          { status: 500 }
        )
      )
    );
    renderPage("/docs");

    expect(await screen.findByText("取得に失敗しました")).toBeInTheDocument();
    const retryBtn = screen.getByRole("button", { name: "Retry" });

    server.use(http.get(`${API_BASE}/api/docs`, () => HttpResponse.json(mockDocsTree)));

    await userEvent.click(retryBtn);

    await waitFor(() => expect(screen.getByText("runbook")).toBeInTheDocument(), {
      timeout: 5000,
    });
  });

  it("highlights selected file in left pane", async () => {
    renderPage("/docs/overview.md");

    const treeNav = await screen.findByRole("navigation", { name: "Docs file tree" });
    const fileBtn = within(treeNav).getByRole("button", { name: "overview.md" });
    expect(fileBtn.className).toMatch(/text-primary/);
  });
});
