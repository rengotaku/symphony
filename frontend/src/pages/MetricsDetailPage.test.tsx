import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { MetricsDetailPage } from "./MetricsDetailPage";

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
