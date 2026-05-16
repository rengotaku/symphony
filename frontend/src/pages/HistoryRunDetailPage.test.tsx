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

function renderPage(id = "PVTI_old-1778000000") {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/runs/history/${id}`]}>
        <Routes>
          <Route path="/runs/history/:id" element={<HistoryRunDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("HistoryRunDetailPage", () => {
  it("renders Log tab in raw mode without a toggle button", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text("[bot] stderr line\n")
      )
    );
    renderPage();
    expect(await screen.findByTestId("raw-log")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /Raw 表示|整形表示/ })
    ).not.toBeInTheDocument();
  });

  it("Events tab toggle switches between parsed and raw views", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () => HttpResponse.text("")),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () =>
        HttpResponse.text(
          JSON.stringify({
            ts: "2026-05-16T11:58:03Z",
            hook: "PreToolUse",
            data: { tool_name: "Read" },
          }) + "\n"
        )
      )
    );
    renderPage();
    const eventsTab = await screen.findByRole("button", { name: /Events/ });
    await userEvent.click(eventsTab);
    await screen.findByRole("button", { name: /Raw 表示/ });
    const toggleBtn = screen.getByRole("button", { name: /Raw 表示/ });
    await userEvent.click(toggleBtn);
    expect(screen.getByTestId("raw-log")).toBeInTheDocument();
  });

  it("switches to events tab and fetches events.jsonl", async () => {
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
    await screen.findByTestId("raw-log");
    const eventsTab = screen.getByRole("button", { name: /Events/ });
    await userEvent.click(eventsTab);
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
    renderPage();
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
    const eventsTab = await screen.findByRole("button", { name: /Events/ });
    await userEvent.click(eventsTab);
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
    const eventsTab = await screen.findByRole("button", { name: /Events/ });
    await userEvent.click(eventsTab);
    await waitFor(() =>
      expect(screen.getByText(/events.jsonl がありません/)).toBeInTheDocument()
    );
  });
});
