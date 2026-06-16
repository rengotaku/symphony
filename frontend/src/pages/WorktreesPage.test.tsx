import { describe, it, expect, vi } from "vitest";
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

  it("renders a duplicate badge in the 重複 column when the same issue has multiple worktrees", async () => {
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
    // New design: dup badge is in the 重複 column with short label "2× #9"
    const badges = await screen.findAllByText(/2× #9/i);
    expect(badges.length).toBeGreaterThanOrEqual(2);
    // title attribute carries the long form
    expect(badges[0]).toHaveAttribute("title", "2 worktrees for #9");
  });

  it("does not render duplicate badge in Branch column", async () => {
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
    await screen.findAllByText(/2× #9/i);
    // The old inline "N worktrees for #X" text must not appear as visible content
    expect(screen.queryByText(/2 worktrees for #9/i)).toBeNull();
  });

  it("hides pagination when rows fit on a single page", async () => {
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    // Default mock has 2 rows (≤20) → no Prev/Next buttons
    expect(screen.queryByRole("button", { name: /Prev/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Next/i })).toBeNull();
  });

  it("shows pagination when rows exceed PAGE_SIZE", async () => {
    const manyRows = Array.from({ length: 25 }, (_, i) => ({
      repo: "symphony",
      owner: "rengotaku",
      path: `/ws/symphony/symphony--feat-issue-${i + 100}-abc`,
      branch: `feat/issue-${i + 100}-abc`,
      head: `sha${i}`,
      created_at: `2026-05-${String(i + 1).padStart(2, "0")}T08:00:00Z`,
      origin: "daemon",
    }));
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () => HttpResponse.json({ data: manyRows }))
    );
    renderPage();
    // Wait for first row to render
    await screen.findByText("feat/issue-100-abc");
    expect(await screen.findByRole("button", { name: /Prev/i })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: /Next/i })).toBeInTheDocument();
    // First page: rows 0-19 visible, row 20 not visible
    expect(screen.getByText("feat/issue-100-abc")).toBeInTheDocument();
    expect(screen.queryByText("feat/issue-120-abc")).toBeNull();
  });

  it("navigates to next page when Next is clicked", async () => {
    const user = userEvent.setup();
    const manyRows = Array.from({ length: 25 }, (_, i) => ({
      repo: "symphony",
      owner: "rengotaku",
      path: `/ws/symphony/symphony--feat-issue-${i + 100}-abc`,
      branch: `feat/issue-${i + 100}-abc`,
      head: `sha${i}`,
      created_at: `2026-05-${String(i + 1).padStart(2, "0")}T08:00:00Z`,
      origin: "daemon",
    }));
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () => HttpResponse.json({ data: manyRows }))
    );
    renderPage();
    await screen.findByText("feat/issue-100-abc");
    await user.click(await screen.findByRole("button", { name: /Next/i }));
    // Page 2: only rows 20-24 visible
    expect(await screen.findByText("feat/issue-120-abc")).toBeInTheDocument();
    expect(screen.queryByText("feat/issue-100-abc")).toBeNull();
  });

  it("renders vs main column with up to date for behind_main=0", async () => {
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
              behind_main: null,
            },
            {
              repo: "symphony",
              owner: "rengotaku",
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              head: "bbb",
              created_at: "2026-05-10T12:00:00Z",
              origin: "daemon",
              behind_main: 0,
            },
          ],
        })
      )
    );
    renderPage();
    expect(await screen.findByText("up to date")).toBeInTheDocument();
  });

  it("renders vs main column with commit count for behind_main>0", async () => {
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({
          data: [
            {
              repo: "symphony",
              owner: "rengotaku",
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              head: "bbb",
              created_at: "2026-05-10T12:00:00Z",
              origin: "daemon",
              behind_main: 5,
            },
          ],
        })
      )
    );
    renderPage();
    expect(await screen.findByText("-5 commits")).toBeInTheDocument();
  });

  // Duplicate badge filter tests
  const dupWorktrees = [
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
  ];

  it("filters worktrees by issue when a duplicate badge is clicked", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({ data: dupWorktrees })
      )
    );
    renderPage();
    const badge = (await screen.findAllByText(/2× #9/i))[0];
    await user.click(badge);
    // main branch row should be hidden
    expect(screen.queryByText("main")).toBeNull();
    // issue-9 rows should remain visible
    expect(screen.getByText("feat/issue-9-abc123")).toBeInTheDocument();
    expect(screen.getByText("feat/issue-9-def456")).toBeInTheDocument();
  });

  it("clears filter when the same duplicate badge is clicked again", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({ data: dupWorktrees })
      )
    );
    renderPage();
    const badge = (await screen.findAllByText(/2× #9/i))[0];
    await user.click(badge);
    expect(screen.queryByText("main")).toBeNull();
    // Click same badge again to toggle off
    await user.click(screen.getAllByText(/2× #9/i)[0]);
    expect(await screen.findByText("main")).toBeInTheDocument();
    expect(screen.getByText("feat/issue-9-abc123")).toBeInTheDocument();
    expect(screen.getByText("feat/issue-9-def456")).toBeInTheDocument();
  });

  it("shows a filter indicator and clear button when duplicate badge filter is active", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({ data: dupWorktrees })
      )
    );
    renderPage();
    const badge = (await screen.findAllByText(/2× #9/i))[0];
    await user.click(badge);
    expect(screen.getByRole("button", { name: /クリア/i })).toBeInTheDocument();
  });

  it("clears filter when the clear button is clicked", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () =>
        HttpResponse.json({ data: dupWorktrees })
      )
    );
    renderPage();
    const badge = (await screen.findAllByText(/2× #9/i))[0];
    await user.click(badge);
    expect(screen.queryByText("main")).toBeNull();
    await user.click(screen.getByRole("button", { name: /クリア/i }));
    expect(await screen.findByText("main")).toBeInTheDocument();
  });

  it("resets to page 1 when duplicate badge filter is activated", async () => {
    const user = userEvent.setup();
    const manyRows = [
      ...Array.from({ length: 20 }, (_, i) => ({
        repo: "symphony",
        owner: "rengotaku",
        path: `/ws/symphony/symphony--feat-issue-${i + 100}-abc`,
        branch: `feat/issue-${i + 100}-abc`,
        head: `sha${i}`,
        created_at: "2026-05-01T08:00:00Z",
        origin: "daemon",
      })),
      {
        repo: "symphony",
        owner: "rengotaku",
        path: "/ws/symphony/symphony--feat-issue-200-abc",
        branch: "feat/issue-200-abc",
        head: "shaA",
        created_at: "2026-05-02T08:00:00Z",
        origin: "daemon",
      },
      {
        repo: "symphony",
        owner: "rengotaku",
        path: "/ws/symphony/symphony--feat-issue-200-def",
        branch: "feat/issue-200-def",
        head: "shaB",
        created_at: "2026-05-03T08:00:00Z",
        origin: "daemon",
      },
    ];
    server.use(
      http.get(`${API_BASE}/api/worktrees`, () => HttpResponse.json({ data: manyRows }))
    );
    renderPage();
    // Navigate to page 2 to see the issue-200 rows
    await user.click(await screen.findByRole("button", { name: /Next/i }));
    expect(await screen.findByText("feat/issue-200-abc")).toBeInTheDocument();
    // Click the dup badge for #200
    await user.click(screen.getAllByText(/2× #200/i)[0]);
    // Filter applied: only 2 rows for #200, pagination hidden (≤20 rows)
    expect(screen.getByText("feat/issue-200-abc")).toBeInTheDocument();
    expect(screen.getByText("feat/issue-200-def")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Prev/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /Next/i })).toBeNull();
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

  // ── GC badge column ────────────────────────────────────────────────────────

  it("renders GC column header in worktree table", async () => {
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    expect(screen.getByRole("columnheader", { name: "GC" })).toBeInTheDocument();
  });

  it("renders GC badge chip for a candidate worktree", async () => {
    renderPage();
    // default mock returns the feat-issue-9 path as GC候補
    const badge = await screen.findByText("GC候補");
    expect(badge).toBeInTheDocument();
  });

  it("applies bg-red-50 class to GC候補 rows", async () => {
    renderPage();
    const branchCell = await screen.findByText("feat/issue-9-abc123");
    const row = branchCell.closest("tr");
    expect(row).not.toBeNull();
    expect(row!.className).toContain("bg-red-50");
  });

  it("renders GC summary chips with counts", async () => {
    renderPage();
    // default mock: 1 GC候補, 0 others
    await screen.findByText("feat/issue-9-abc123");
    await waitFor(() => {
      expect(screen.getByText(/^全 1$/)).toBeInTheDocument();
      expect(screen.getByText(/^safe 0$/)).toBeInTheDocument();
      expect(screen.getByText(/^stale 0$/)).toBeInTheDocument();
    });
  });

  it("renders the Dry-run スキャン button", async () => {
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    await waitFor(() => {
      expect(
        screen.getByRole("button", { name: /Dry-run スキャン/ })
      ).toBeInTheDocument();
    });
  });

  it("calls POST /api/worktrees/gc/scan when scan button is clicked", async () => {
    const user = userEvent.setup();
    let scanCalled = false;
    server.use(
      http.post(`${API_BASE}/api/worktrees/gc/scan`, () => {
        scanCalled = true;
        return HttpResponse.json({ ok: true, triggered: false });
      })
    );
    renderPage();
    const btn = await screen.findByRole("button", { name: /Dry-run スキャン/ });
    await user.click(btn);
    await waitFor(() => expect(scanCalled).toBe(true));
  });

  it("shows no GC badge for worktrees not in candidates list", async () => {
    server.use(
      http.get(`${API_BASE}/api/worktrees/gc/candidates`, () =>
        HttpResponse.json({ data: [], mode: "dry_run" })
      )
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    // When candidates is empty, no badge chips should be in rows
    expect(screen.queryByText("GC候補")).toBeNull();
    expect(screen.queryByText("safe")).toBeNull();
  });

  // ── GC status filter ──────────────────────────────────────────────────────

  it("GC候補 chip filters worktrees to only GC候補 rows", async () => {
    const user = userEvent.setup();
    // default mock: feat/issue-9-abc123 is GC候補, the rest are not in candidates
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    // Click the GC候補 chip (button with "GC候補 1" text)
    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip);

    // Status filter banner should appear
    await waitFor(() => {
      expect(screen.getByText(/Status フィルタ中/)).toBeInTheDocument();
    });

    // Only the GC候補 row (feat/issue-9-abc123) should be visible
    expect(screen.getByText("feat/issue-9-abc123")).toBeInTheDocument();
  });

  it("clicking active GC候補 chip again clears status filter", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip); // activate
    await waitFor(() =>
      expect(screen.getByText(/Status フィルタ中/)).toBeInTheDocument()
    );

    await user.click(chip); // deactivate
    await waitFor(() => expect(screen.queryByText(/Status フィルタ中/)).toBeNull());
  });

  it("全 chip clears status filter", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const gcChip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(gcChip); // activate GC filter
    await waitFor(() =>
      expect(screen.getByText(/Status フィルタ中/)).toBeInTheDocument()
    );

    const allChip = await screen.findByRole("button", { name: /^全/ });
    await user.click(allChip); // clear
    await waitFor(() => expect(screen.queryByText(/Status フィルタ中/)).toBeNull());
  });

  it("does not show bulk delete button in dry_run mode", async () => {
    const user = userEvent.setup();
    // default mock uses dry_run mode
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip);

    // No bulk delete button should appear in dry_run mode
    expect(screen.queryByRole("button", { name: /一括削除/ })).toBeNull();
  });

  it("shows bulk delete button in auto_delete mode when GC候補 filter active", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees/gc/candidates`, () =>
        HttpResponse.json({
          data: [
            {
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              thread_key: "rengotaku/symphony#9",
              badge: "GC候補",
              reason: "dry_run",
            },
          ],
          mode: "auto_delete",
        })
      )
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip);

    // Bulk delete button should appear
    await waitFor(() => {
      expect(
        screen.getByRole("button", { name: /GC候補を一括削除/ })
      ).toBeInTheDocument();
    });
  });

  it("clicking bulk delete button shows confirmation modal", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/worktrees/gc/candidates`, () =>
        HttpResponse.json({
          data: [
            {
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              thread_key: "rengotaku/symphony#9",
              badge: "GC候補",
              reason: "dry_run",
            },
          ],
          mode: "auto_delete",
        })
      )
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip);

    const bulkBtn = await screen.findByRole("button", { name: /GC候補を一括削除/ });
    await user.click(bulkBtn);

    // Confirmation modal should appear
    await waitFor(() => {
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      expect(screen.getByText("GC候補を一括削除?")).toBeInTheDocument();
    });
  });

  it("calls POST /api/worktrees/gc/remove-all on bulk delete confirm", async () => {
    const user = userEvent.setup();
    let removeAllCalled = false;
    server.use(
      http.get(`${API_BASE}/api/worktrees/gc/candidates`, () =>
        HttpResponse.json({
          data: [
            {
              path: "/ws/symphony/symphony--feat-issue-9-abc123",
              branch: "feat/issue-9-abc123",
              thread_key: "rengotaku/symphony#9",
              badge: "GC候補",
              reason: "dry_run",
            },
          ],
          mode: "auto_delete",
        })
      ),
      http.post(`${API_BASE}/api/worktrees/gc/remove-all`, () => {
        removeAllCalled = true;
        return HttpResponse.json({
          removed: [{ path: "/ws/symphony/symphony--feat-issue-9-abc123" }],
          failed: [],
        });
      })
    );
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const chip = await screen.findByRole("button", { name: /^GC候補/ });
    await user.click(chip);
    const bulkBtn = await screen.findByRole("button", { name: /GC候補を一括削除/ });
    await user.click(bulkBtn);

    const confirmBtn = await screen.findByRole("button", { name: /1 件削除/ });
    await user.click(confirmBtn);

    await waitFor(() => expect(removeAllCalled).toBe(true));
  });

  // ── GC history section ─────────────────────────────────────────────────────

  it("renders collapsible GC 履歴 section", async () => {
    renderPage();
    await screen.findByText("feat/issue-9-abc123");
    expect(screen.getByText("GC 履歴")).toBeInTheDocument();
  });

  it("shows GC history events when section is opened", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderPage();
    await screen.findByText("feat/issue-9-abc123");

    const summary = screen.getByText("GC 履歴");
    await user.click(summary);

    expect(await screen.findByText("worktree.gc_skipped")).toBeInTheDocument();
    expect(await screen.findByText("rengotaku/symphony#9")).toBeInTheDocument();
    vi.useRealTimers();
  });
});
