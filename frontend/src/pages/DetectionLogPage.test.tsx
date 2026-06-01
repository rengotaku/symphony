import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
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

  it("sends exclude_synthetic=true by default (ユーザー操作のみ ON)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    expect(capturedUrls[0]).toContain("exclude_synthetic=true");
  });

  it("hides 'ユーザー操作のみ' filter button by default, shows 'すべて（synthetic 含む）' when clicked", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    // Wait for initial render with exclude_synthetic=true
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    expect(capturedUrls[capturedUrls.length - 1]).toContain("exclude_synthetic=true");

    // Click "すべて（synthetic 含む）" to disable the filter
    const allButton = await screen.findByText("すべて（synthetic 含む）");
    await userEvent.click(allButton);

    await waitFor(() => {
      const lastUrl = capturedUrls[capturedUrls.length - 1];
      expect(lastUrl).not.toContain("exclude_synthetic=true");
    });
  });

  it("shows synthetic badge with purple style for kind='synthetic'", async () => {
    server.use(
      http.get(`${API_BASE}/api/detection-events`, () =>
        HttpResponse.json({
          data: [
            {
              id: 1,
              kind: "synthetic",
              thread_key: "owner/repo#42",
              external_id: "synthetic-owner_repo_42-99999",
              github_created_at: "2026-05-28T09:00:00Z",
              detected_at: "2026-05-28T09:00:01Z",
              started_at: "2026-05-28T09:00:02Z",
              completed_at: "2026-05-28T09:00:03Z",
              lag_ms: 1000,
              op: "bot.in_review_ci.inject",
              attrs: '{"body":"ci.pass","user_login":"system"}',
              skip_reason: "",
            },
          ],
          total: 1,
        })
      )
    );
    // Render without exclude_synthetic (to show synthetic rows).
    // We override the default by rendering and then clicking "すべて".
    renderPage();
    const allButton = await screen.findByText("すべて（synthetic 含む）");
    await userEvent.click(allButton);

    // The table row kind cell should contain a <span> badge with "synthetic".
    // getAllByText to handle the kind-filter button also having "synthetic".
    const matches = await screen.findAllByText("synthetic");
    const badge = matches.find(
      (el) => el.tagName === "SPAN" && el.className.includes("bg-purple-100")
    );
    expect(badge).toBeDefined();
  });

  it("shows all eleven skip_reason Japanese labels including new #517 reasons", async () => {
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
      { reason: "throttle_skipped", label: "throttle skip (turn cap)" },
      { reason: "session_limit_only", label: "session limit のみ" },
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

  it("renders 区分 filter buttons for skip_reason (#517)", async () => {
    renderPage();
    // All four filter options should be visible by default.
    expect(await screen.findByText("実質完了")).toBeInTheDocument();
    expect(screen.getByText("session limit のみ")).toBeInTheDocument();
    expect(screen.getByText("throttle skip")).toBeInTheDocument();
  });

  it("sends skip_reason=__none__ when '実質完了' filter is clicked (#517)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));

    const btn = await screen.findByText("実質完了");
    await userEvent.click(btn);

    await waitFor(() => {
      const lastUrl = capturedUrls[capturedUrls.length - 1];
      expect(lastUrl).toContain("skip_reason=__none__");
    });
  });

  it("sends skip_reason=throttle_skipped when 'throttle skip' filter is clicked (#517)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));

    const btn = await screen.findByText("throttle skip");
    await userEvent.click(btn);

    await waitFor(() => {
      const lastUrl = capturedUrls[capturedUrls.length - 1];
      expect(lastUrl).toContain("skip_reason=throttle_skipped");
    });
  });

  it("sends skip_reason=session_limit_only when 'session limit のみ' filter is clicked (#517)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));

    const btn = await screen.findByText("session limit のみ");
    await userEvent.click(btn);

    await waitFor(() => {
      const lastUrl = capturedUrls[capturedUrls.length - 1];
      expect(lastUrl).toContain("skip_reason=session_limit_only");
    });
  });

  it("does not send skip_reason when 'すべて' filter is active (default state) (#517)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));

    const lastUrl = capturedUrls[capturedUrls.length - 1];
    expect(lastUrl).not.toContain("skip_reason=");
  });

  it("sends exclude_no_mention=true by default (#579)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    expect(capturedUrls[0]).toContain("exclude_no_mention=true");
  });

  it("shows 'メンション未検出も表示' checkbox in the filter area (#579)", async () => {
    renderPage();
    expect(await screen.findByLabelText("メンション未検出も表示")).toBeInTheDocument();
  });

  it("does not send exclude_no_mention when 'メンション未検出も表示' checkbox is checked (#579)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    expect(capturedUrls[capturedUrls.length - 1]).toContain("exclude_no_mention=true");

    const checkbox = await screen.findByLabelText("メンション未検出も表示");
    await userEvent.click(checkbox);

    await waitFor(() => {
      const lastUrl = capturedUrls[capturedUrls.length - 1];
      expect(lastUrl).not.toContain("exclude_no_mention=true");
    });
  });

  it("sends exclude_no_mention=true after 'フィルタをクリア' resets the checkbox (#579)", async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(`${API_BASE}/api/detection-events`, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ data: [], total: 0 });
      })
    );
    renderPage();
    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));

    // Enable the checkbox (show no_mention).
    const checkbox = await screen.findByLabelText("メンション未検出も表示");
    await userEvent.click(checkbox);
    await waitFor(() => {
      const last = capturedUrls[capturedUrls.length - 1];
      expect(last).not.toContain("exclude_no_mention=true");
    });

    // Click "フィルタをクリア" to reset.
    const clearBtn = await screen.findByText("フィルタをクリア");
    await userEvent.click(clearBtn);

    await waitFor(() => {
      const last = capturedUrls[capturedUrls.length - 1];
      expect(last).toContain("exclude_no_mention=true");
    });
  });
});
