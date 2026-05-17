import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, within } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { MetricsDetailPage } from "./MetricsDetailPage";

const API_BASE_HISTORY = "http://localhost:8080";

const API_BASE = "http://localhost:8080";

function renderDetail(itemId: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/runs/${itemId}`]}>
        <Routes>
          <Route path="/runs/:itemId" element={<MetricsDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("MetricsDetailPage", () => {
  it("renders metric detail fields", async () => {
    renderDetail("PVTI_1");
    expect(await screen.findByText("PVTI_1")).toBeInTheDocument();
    expect(screen.getByText("rengotaku/symphony")).toBeInTheDocument();
    expect(screen.getByText("12,345")).toBeInTheDocument();
    expect(
      screen.getByText(/~\/\.config\/symphony\/logs\/PVTI_1\.log/)
    ).toBeInTheDocument();
  });

  it("shows the error state on 404", async () => {
    server.use(
      http.get(`${API_BASE}/api/metrics/:itemId`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "metric not found" } },
          { status: 404 }
        )
      )
    );
    renderDetail("missing");
    expect(await screen.findByText(/Failed to load metric/i)).toBeInTheDocument();
  });

  it("shows Past runs section with empty state when history returns 0 rows", async () => {
    // Default mock handler returns empty data — verify empty-state text.
    renderDetail("PVTI_1");
    expect(await screen.findByText("PVTI_1")).toBeInTheDocument();
    expect(await screen.findByText("No past runs yet.")).toBeInTheDocument();
  });

  it("renders 3 impl + 2 qa past run rows in time-descending order", async () => {
    server.use(
      http.get(`${API_BASE_HISTORY}/api/metrics/:itemId/history`, () =>
        HttpResponse.json({
          data: [
            {
              kind: "qa",
              run_id: "owner_repo_9-1777626000",
              started_at: "2026-05-01T09:00:00Z",
              ended_at: "2026-05-01T09:30:00Z",
              status: "log only",
              cause: "",
              duration_sec: 0,
              attempt: 1,
              source: "owner/repo#9",
            },
            {
              kind: "impl",
              run_id: "PVTI_1_attempt-3-1777622400",
              started_at: "2026-05-01T08:00:00Z",
              ended_at: "2026-05-01T08:45:00Z",
              status: "In review",
              cause: "rate_limit",
              duration_sec: 2700,
              attempt: 3,
              source: "symphony--feat",
            },
            {
              kind: "qa",
              run_id: "owner_repo_9-1777618800",
              started_at: "2026-05-01T07:00:00Z",
              ended_at: "2026-05-01T07:20:00Z",
              status: "log only",
              cause: "",
              duration_sec: 0,
              attempt: 1,
              source: "owner/repo#9",
            },
            {
              kind: "impl",
              run_id: "PVTI_1_attempt-2-1777615200",
              started_at: "2026-05-01T06:00:00Z",
              ended_at: "2026-05-01T06:50:00Z",
              status: "Done",
              cause: "",
              duration_sec: 3000,
              attempt: 2,
              source: "symphony--feat",
            },
            {
              kind: "impl",
              run_id: "PVTI_1-1777611600",
              started_at: "2026-05-01T05:00:00Z",
              ended_at: "2026-05-01T05:40:00Z",
              status: "Done",
              cause: "",
              duration_sec: 2400,
              attempt: 1,
              source: "symphony--feat",
            },
          ],
          meta: { impl_count: 3, qa_count: 2, truncated: false },
        })
      )
    );

    renderDetail("PVTI_1");
    expect(await screen.findByText("PVTI_1")).toBeInTheDocument();
    // Header shows total count.
    expect(await screen.findByText("Past runs (5)")).toBeInTheDocument();

    // All 5 rows are rendered.
    const table = screen.getByRole("table");
    const rows = within(table).getAllByRole("row");
    // 1 header row + 5 data rows
    expect(rows).toHaveLength(6);

    // First data row should be QA (09:00).
    const firstDataRow = rows[1];
    expect(within(firstDataRow).getByText("QA")).toBeInTheDocument();

    // View logs links point to /runs/history/<run_id>.
    const links = within(table).getAllByRole("link", { name: "View logs" });
    expect(links).toHaveLength(5);
    expect(links[0]).toHaveAttribute("href", "/runs/history/owner_repo_9-1777626000");
  });

  it("shows 'No past runs yet.' when history returns 0 rows", async () => {
    renderDetail("PVTI_1");
    expect(await screen.findByText("No past runs yet.")).toBeInTheDocument();
  });

  it("shows truncated banner when meta.truncated is true", async () => {
    server.use(
      http.get(`${API_BASE_HISTORY}/api/metrics/:itemId/history`, () =>
        HttpResponse.json({
          data: [],
          meta: { impl_count: 0, qa_count: 0, truncated: true },
        })
      )
    );
    renderDetail("PVTI_1");
    expect(await screen.findByText(/showing first 100/i)).toBeInTheDocument();
  });

  // issue #71 回帰防止: SPA のネストルート `/runs/<itemId>` から `getMetric`
  // を呼んだ際、ky が相対 URL 解決を始めて `/runs/api/metrics/<itemId>` を
  // 叩いてしまうと SPA フォールバックの HTML が返り JSON parse で爆発する。
  // 必ず絶対パス `/api/metrics/<itemId>` (= `http://localhost:8080/api/...`)
  // が叩かれることをサーバ側受信 URL で確認する。
  it("requests the absolute /api/metrics/:itemId path from a nested SPA route", async () => {
    let receivedURL: string | null = null;
    server.use(
      http.get(`${API_BASE}/api/metrics/:itemId`, ({ request, params }) => {
        receivedURL = request.url;
        return HttpResponse.json({
          data: {
            item_id: params.itemId,
            issue_url: "",
            repo: "rengotaku/symphony",
            issue_kind: "feature",
            model: "claude-sonnet-4-6",
            input_tokens: 0,
            output_tokens: 0,
            cache_read: 0,
            cache_write: 0,
            duration_sec: 0,
            exit_code: 0,
            status: "Done",
            started_at: "2026-05-12T10:00:00Z",
            finished_at: "2026-05-12T10:00:01Z",
            log_file: null,
          },
        });
      })
    );

    const itemId = "PVTI_lAHOADGAFs4BWfYuzgrtL6k";
    renderDetail(itemId);
    expect(await screen.findByText(itemId)).toBeInTheDocument();

    expect(receivedURL).not.toBeNull();
    const parsed = new URL(receivedURL!);
    expect(parsed.pathname).toBe(`/api/metrics/${itemId}`);
    expect(parsed.pathname).not.toMatch(/^\/runs\//);
  });
});
