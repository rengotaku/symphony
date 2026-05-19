import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { HistoryRunDetailPage } from "./HistoryRunDetailPage";

const API_BASE = "http://localhost:8080";

function renderPage(id = "PVTI_old-1778000000", searchParams = "") {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/runs/history/${id}${searchParams}`]}>
        <Routes>
          <Route path="/runs/history/:id" element={<HistoryRunDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("HistoryRunDetailPage", () => {
  it("events tab is the default (no raw-log shown on initial render)", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text("[bot] stderr line\n")
      ),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () => HttpResponse.text(""))
    );
    renderPage();
    await screen.findByText(/events.jsonl がありません/);
    expect(screen.queryByTestId("raw-log")).not.toBeInTheDocument();
  });

  it("renders Raw tab in raw mode without a toggle button", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text("[bot] stderr line\n")
      ),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () => HttpResponse.text(""))
    );
    renderPage();
    const rawTab = await screen.findByRole("button", { name: "Raw" });
    await userEvent.click(rawTab);
    expect(await screen.findByTestId("raw-log")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /Raw 表示|整形表示/ })
    ).not.toBeInTheDocument();
  });

  it("events tab is the default and fetches events.jsonl on initial render", async () => {
    let calledEvents = false;
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text("[bot] some stderr\n")
      ),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () => {
        calledEvents = true;
        return HttpResponse.text(
          '{"hook":"PreToolUse","data":{"tool_name":"Bash"},"ts":"2026-05-01T00:00:00Z"}\n'
        );
      })
    );
    renderPage();
    await waitFor(() => expect(calledEvents).toBe(true));
  });

  it("renders the not-found alert when the log endpoint returns 404", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "log not found" } },
          { status: 404 }
        )
      )
    );
    // Render on Raw tab so the log panel (and its 404) is visible;
    // eventsQuery is disabled when tab=raw, so no events mock needed.
    renderPage("PVTI_old-1778000000", "?tab=raw");
    expect(await screen.findByText(/Not found/i)).toBeInTheDocument();
  });

  it("renders hook events with hook kind badge in Events tab (not '?' or 'unknown')", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () => HttpResponse.text("")),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () =>
        HttpResponse.text(
          JSON.stringify({
            ts: "2026-05-16T11:58:03.949Z",
            hook: "InstructionsLoaded",
            data: {
              file_path: "/path/to/instructions.md",
              memory_type: "User",
              hook_event_name: "InstructionsLoaded",
            },
          }) + "\n"
        )
      )
    );
    renderPage();
    // Events is the default tab — no click needed
    await waitFor(() => {
      expect(screen.getByTestId("event-timeline")).toBeInTheDocument();
    });
    expect(screen.queryByText("?")).not.toBeInTheDocument();
    expect(screen.queryByText("unknown")).not.toBeInTheDocument();
    // The summary should contain information about the hook
    expect(screen.getByText(/instructions\.md/)).toBeInTheDocument();
  });

  it("renders the empty-events state when events.jsonl is missing for past runs", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () => HttpResponse.text("")),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () => HttpResponse.text(""))
    );
    renderPage();
    // Events is the default tab — no click needed
    await waitFor(() =>
      expect(screen.getByText(/events.jsonl がありません/)).toBeInTheDocument()
    );
  });
});
