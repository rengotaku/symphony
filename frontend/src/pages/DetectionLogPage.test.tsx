import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { DetectionLogPage } from "./DetectionLogPage";

const API_BASE = "http://localhost:8080";

function renderPage() {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/detection-log"]}>
        <Routes>
          <Route path="/detection-log" element={<DetectionLogPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("DetectionLogPage", () => {
  it("renders rows from /api/detection-events", async () => {
    renderPage();
    expect(await screen.findByText("owner/repo#1")).toBeInTheDocument();
    expect(screen.getByText("owner/repo#2")).toBeInTheDocument();
  });

  it("shows '処理対象外（メンション未検出）' for rows with skip_reason=no_mention", async () => {
    renderPage();
    expect(await screen.findByText("処理対象外（メンション未検出）")).toBeInTheDocument();
  });

  it("shows '—' for rows without skip_reason", async () => {
    renderPage();
    await screen.findByText("owner/repo#1");
    const dashes = screen.getAllByText("—");
    expect(dashes.length).toBeGreaterThan(0);
  });

  it("shows the empty state when there are no events", async () => {
    server.use(
      http.get(`${API_BASE}/api/detection-events`, () =>
        HttpResponse.json({ data: [], total: 0 })
      )
    );
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/まだ検知履歴がありません/i)).toBeInTheDocument()
    );
  });

  it("shows the error UI when the API fails", async () => {
    server.use(
      http.get(`${API_BASE}/api/detection-events`, () =>
        HttpResponse.json(
          { error: { code: "QUERY_FAILED", message: "db error" } },
          { status: 500 }
        )
      )
    );
    renderPage();
    expect(
      await screen.findByText(/Detection Log の取得に失敗しました/i)
    ).toBeInTheDocument();
  });

  it("shows all nine skip_reason Japanese labels", async () => {
    const reasons = [
      { reason: "no_mention", label: "メンション未検出" },
      { reason: "author_not_allowed", label: "送信者対象外" },
      { reason: "scope_missing", label: "スコープ未設定" },
      { reason: "external_pr_parent_unknown", label: "PR 親 Issue 不明" },
      { reason: "scope_missing_pr", label: "PR 親 Issue がスコープ外" },
      { reason: "shutdown", label: "シャットダウン" },
      { reason: "not_rocket_reaction", label: "🚀 以外の reaction" },
      { reason: "reactor_not_allowed", label: "reaction 送信者対象外" },
      { reason: "duplicate_rocket", label: "🚀 重複" },
    ];

    server.use(
      http.get(`${API_BASE}/api/detection-events`, () =>
        HttpResponse.json({
          data: reasons.map((r, i) => ({
            id: i + 1,
            kind: "issue_comment",
            thread_key: `owner/repo#${i + 1}`,
            external_id: `c-${i + 1}`,
            github_created_at: "2026-05-28T09:00:00Z",
            detected_at: "2026-05-28T09:00:01Z",
            started_at: "",
            completed_at: "",
            lag_ms: 500,
            op: "issues.FetchComments",
            attrs: '{"user_login":"alice"}',
            skip_reason: r.reason,
          })),
          total: reasons.length,
        })
      )
    );

    renderPage();

    for (const { label } of reasons) {
      expect(await screen.findByText(`処理対象外（${label}）`)).toBeInTheDocument();
    }
  });
});
