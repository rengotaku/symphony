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
  it("renders parsed log lines from the log endpoint", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text(
          '{"kind":"heartbeat","phase":"writing","tools":3,"api":1,"last_tool":"Bash"}\n' +
            '{"type":"assistant","message":{"content":[{"type":"text","text":"hello world"}]}}\n'
        )
      )
    );
    renderPage();
    expect(await screen.findByText(/2 行/)).toBeInTheDocument();
    expect(screen.getByText("hello world")).toBeInTheDocument();
  });

  it("toggles between parsed and raw views", async () => {
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text('{"type":"assistant","message":{"content":[{"type":"text","text":"abc"}]}}\n')
      )
    );
    renderPage();
    await screen.findByText("abc");
    const button = screen.getByRole("button", { name: /Raw 表示/ });
    await userEvent.click(button);
    expect(screen.getByTestId("raw-log")).toBeInTheDocument();
  });

  it("switches to events tab and fetches events.jsonl", async () => {
    let calledEvents = false;
    server.use(
      http.get(`${API_BASE}/api/runs/history/:id/log`, () =>
        HttpResponse.text('{"type":"assistant","message":{"content":[{"type":"text","text":"log line"}]}}\n')
      ),
      http.get(`${API_BASE}/api/runs/history/:id/events`, () => {
        calledEvents = true;
        return HttpResponse.text(
          '{"hook":"PreToolUse","tool_name":"Bash","ts":"2026-05-01T00:00:00Z"}\n'
        );
      })
    );
    renderPage();
    await screen.findByText("log line");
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
