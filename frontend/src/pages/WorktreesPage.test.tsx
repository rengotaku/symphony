import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen, waitFor, within } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { WorktreesPage } from "./WorktreesPage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/worktrees"]}>
        <Routes>
          <Route path="/worktrees" element={<WorktreesPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("WorktreesPage", () => {
  it("renders worktrees from /api/worktrees", async () => {
    renderPage();
    expect(await screen.findByText("feat/issue-9-abc123")).toBeInTheDocument();
    expect(
      screen.getByText("/home/u/Workspace/symphony/symphony--feat-issue-9-abc123")
    ).toBeInTheDocument();
  });

  it("disables Remove on the main branch row", async () => {
    renderPage();
    const mainCell = await screen.findByText("main");
    const row = mainCell.closest("tr");
    expect(row).not.toBeNull();
    const removeBtn = within(row as HTMLElement).getByRole("button", { name: /Remove/i });
    expect(removeBtn).toBeDisabled();
  });

  it("renders the empty state when no worktrees exist", async () => {
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () => HttpResponse.json({ data: [] }))
    );
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/worktree がまだありません/i)).toBeInTheDocument()
    );
  });

  it("submits the clone form and refreshes the list", async () => {
    const user = userEvent.setup();
    let cloneCalled = false;
    server.use(
      http.post(`${API_BASE}/api/worktrees/clone`, async ({ request }) => {
        cloneCalled = true;
        const body = (await request.json()) as { repo?: string };
        expect(body.repo).toBe("owner/new-repo");
        return HttpResponse.json(
          { data: { repo: body.repo, path: "/home/u/Workspace/new-repo/main" } },
          { status: 201 }
        );
      })
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const input = screen.getByLabelText(/Repository \(owner\/repo/i);
    await user.type(input, "owner/new-repo");
    await user.click(screen.getByRole("button", { name: /^Clone$/ }));

    await waitFor(() => expect(cloneCalled).toBe(true));
    expect(await screen.findByText(/Cloned owner\/new-repo/)).toBeInTheDocument();
  });

  it("submits the add form with an issue URL", async () => {
    const user = userEvent.setup();
    let addCalled = false;
    server.use(
      http.post(`${API_BASE}/api/worktrees`, async ({ request }) => {
        addCalled = true;
        const body = (await request.json()) as { issue_url?: string };
        expect(body.issue_url).toBe("https://github.com/owner/repo/issues/77");
        return HttpResponse.json(
          {
            data: {
              path: "/home/u/Workspace/repo/repo--feat-issue-77-xyz",
              branch: "feat/issue-77-xyz",
            },
          },
          { status: 201 }
        );
      })
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const input = screen.getByLabelText(/Issue URL/i);
    await user.type(input, "https://github.com/owner/repo/issues/77");
    await user.click(screen.getByRole("button", { name: /^Add$/ }));

    await waitFor(() => expect(addCalled).toBe(true));
    expect(await screen.findByText(/Added feat\/issue-77-xyz/)).toBeInTheDocument();
  });

  it("confirms before deleting a worktree", async () => {
    const user = userEvent.setup();
    let removeCalled = false;
    server.use(
      http.delete(`${API_BASE}/api/worktrees`, async ({ request }) => {
        removeCalled = true;
        const body = (await request.json()) as { path?: string };
        expect(body.path).toBe(
          "/home/u/Workspace/symphony/symphony--feat-issue-9-abc123"
        );
        return new HttpResponse(null, { status: 204 });
      })
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const issueRow = (await screen.findByText("feat/issue-9-abc123")).closest("tr");
    expect(issueRow).not.toBeNull();
    await user.click(
      within(issueRow as HTMLElement).getByRole("button", { name: /Remove/i })
    );

    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: /^Remove$/ }));

    await waitFor(() => expect(removeCalled).toBe(true));
    expect(await screen.findByText(/Removed/)).toBeInTheDocument();
  });

  it("renders a link to the issue page for symphony-convention branches", async () => {
    renderPage();
    const link = await screen.findByRole("link", { name: /feat\/issue-9-abc123/i });
    expect(link).toHaveAttribute("href", "/issues/rengotaku/symphony/9");
  });

  it("renders a daemon origin badge when origin is daemon", async () => {
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    expect(screen.getByText("daemon")).toBeInTheDocument();
  });

  it("does not render a link for the main branch", async () => {
    renderPage();
    await screen.findByText("main");
    const mainCell = screen.getByText("main");
    expect(mainCell.closest("a")).toBeNull();
  });

  it("renders a duplicate badge when the same issue has multiple worktrees", async () => {
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({
          data: [
            {
              repo: "symphony",
              owner: "rengotaku",
              path: "/ws/symphony/main",
              branch: "main",
              head: "aaa",
              created_at: "2026-05-01T08:00:00Z",
              origin: "",
            },
            {
              repo: "symphony",
              owner: "rengotaku",
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              head: "bbb",
              created_at: "2026-05-10T12:00:00Z",
              origin: "daemon",
            },
            {
              repo: "symphony",
              owner: "rengotaku",
              path: "/ws/symphony/symphony--feat-issue-9-def456",
              branch: "feat/issue-9-def456",
              head: "ccc",
              created_at: "2026-05-11T09:00:00Z",
              origin: "manual",
            },
          ],
        })
      )
    );
    renderPage();
    const badges = await screen.findAllByText(/2 worktrees for #9/i);
    expect(badges.length).toBeGreaterThanOrEqual(2);
  });

  it("shows the API error message on clone failure", async () => {
    const user = userEvent.setup();
    server.use(
      http.post(`${API_BASE}/api/worktrees/clone`, () =>
        HttpResponse.json(
          { error: { code: "ALREADY_RUNNING", message: "clone in progress" } },
          { status: 409 }
        )
      )
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    await user.type(screen.getByLabelText(/Repository \(owner\/repo/i), "owner/repo");
    await user.click(screen.getByRole("button", { name: /^Clone$/ }));
    expect(await screen.findByText(/clone in progress/i)).toBeInTheDocument();
  });
});
