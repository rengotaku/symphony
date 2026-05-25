import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { TooltipProvider } from "@/components/ui/tooltip";
import { SystemLogPage } from "./SystemLogPage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <TooltipProvider>
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/system-log"]}>
          <Routes>
            <Route path="/system-log" element={<SystemLogPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TooltipProvider>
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
      expect(screen.getByText(/システムログがありません/i)).toBeInTheDocument()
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

  it("shows total count in range format", async () => {
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/全 2 件中 1〜2 件を表示/)).toBeInTheDocument()
    );
  });

  it("displays time in absolute and relative format", async () => {
    renderPage();
    await screen.findByText("projects.UpdateStatus");
    await waitFor(() => {
      const cells = screen.getAllByText(/\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2} \(/);
      expect(cells.length).toBeGreaterThan(0);
    });
  });

  it("Prev button is disabled on the first page", async () => {
    renderPage();
    await screen.findByText("projects.UpdateStatus");
    const prevBtn = screen.getByRole("button", { name: /Prev/ });
    expect(prevBtn).toBeDisabled();
  });

  it("Next button is disabled when all items are already displayed", async () => {
    // default mock: total=2, data.length=2 → Next should be disabled
    renderPage();
    await screen.findByText("projects.UpdateStatus");
    const nextBtn = screen.getByRole("button", { name: /Next/ });
    expect(nextBtn).toBeDisabled();
  });

  it("clicking Next loads the second page with offset", async () => {
    const capturedOffsets: number[] = [];
    server.use(
      http.get(`${API_BASE}/api/sys-events`, ({ request }) => {
        const url = new URL(request.url);
        const offset = Number(url.searchParams.get("offset") ?? 0);
        capturedOffsets.push(offset);
        if (offset === 0) {
          return HttpResponse.json({
            data: [
              {
                id: 1,
                ts: "2026-05-19T10:00:00Z",
                op: "page1.Operation",
                phase: "ok",
                op_id: "uuid-1",
                scope: "daemon",
                target_repo: "",
                duration_ms: 0,
                level: "INFO",
                error: "",
                attrs: "{}",
              },
            ],
            total: 400,
          });
        }
        return HttpResponse.json({
          data: [
            {
              id: 201,
              ts: "2026-05-18T10:00:00Z",
              op: "page2.Operation",
              phase: "ok",
              op_id: "uuid-201",
              scope: "daemon",
              target_repo: "",
              duration_ms: 0,
              level: "INFO",
              error: "",
              attrs: "{}",
            },
          ],
          total: 400,
        });
      })
    );

    const user = userEvent.setup();
    renderPage();

    await screen.findByText("page1.Operation");

    const nextBtn = screen.getByRole("button", { name: /Next/ });
    expect(nextBtn).not.toBeDisabled();
    await user.click(nextBtn);

    await screen.findByText("page2.Operation");
    expect(capturedOffsets).toContain(200);
  });

  it("truncates long error messages and shows full text in tooltip on hover", async () => {
    const longError =
      "connection refused: dial tcp 127.0.0.1:5432: connect: connection refused — retried 5 times without success";
    server.use(
      http.get(`${API_BASE}/api/sys-events`, () =>
        HttpResponse.json({
          data: [
            {
              id: 1,
              ts: "2026-05-19T10:00:00Z",
              op: "db.Query",
              phase: "error",
              op_id: "uuid-err-1",
              scope: "daemon",
              target_repo: "",
              duration_ms: 100,
              level: "ERROR",
              error: longError,
              attrs: "{}",
            },
          ],
          total: 1,
        })
      )
    );

    const user = userEvent.setup();
    renderPage();
    await screen.findByText("db.Query");

    const trigger = screen.getByText(longError);
    expect(trigger).toHaveClass("truncate");

    await user.hover(trigger);

    await waitFor(() => {
      expect(screen.getByRole("tooltip")).toBeInTheDocument();
      expect(screen.getByRole("tooltip")).toHaveTextContent(longError);
    });
  });

  it("does not show tooltip when error cell is empty", async () => {
    renderPage();
    await screen.findByText("projects.UpdateStatus");

    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("clicking Next then Prev returns to the first page", async () => {
    server.use(
      http.get(`${API_BASE}/api/sys-events`, ({ request }) => {
        const url = new URL(request.url);
        const offset = Number(url.searchParams.get("offset") ?? 0);
        return HttpResponse.json({
          data: [
            {
              id: offset === 0 ? 1 : 201,
              ts: "2026-05-19T10:00:00Z",
              op: offset === 0 ? "page1.Operation" : "page2.Operation",
              phase: "ok",
              op_id: `uuid-${offset === 0 ? 1 : 201}`,
              scope: "daemon",
              target_repo: "",
              duration_ms: 0,
              level: "INFO",
              error: "",
              attrs: "{}",
            },
          ],
          total: 400,
        });
      })
    );

    const user = userEvent.setup();
    renderPage();

    await screen.findByText("page1.Operation");

    await user.click(screen.getByRole("button", { name: /Next/ }));
    await screen.findByText("page2.Operation");

    await user.click(screen.getByRole("button", { name: /Prev/ }));
    await screen.findByText("page1.Operation");
  });
});
