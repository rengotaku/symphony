import { describe, it, expect } from "vitest";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { lastMockEventSource } from "@/test/mocks/event-source";
import { RunLivePage } from "./RunLivePage";

function renderPage(runId = "PVTI_abc-1778444770") {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[`/runs/live/${runId}`]}>
        <Routes>
          <Route path="/runs/live/:runId" element={<RunLivePage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("RunLivePage", () => {
  it("opens an SSE connection scoped to the run_id", async () => {
    renderPage();
    await screen.findByText("PVTI_abc-1778444770");
    const es = lastMockEventSource();
    expect(es).toBeDefined();
    expect(es!.url).toContain("/api/runs/PVTI_abc-1778444770/log");
  });

  it("renders the heartbeat panel after a successful heartbeat fetch", async () => {
    renderPage();
    expect(await screen.findByTestId("heartbeat-panel")).toBeInTheDocument();
    expect(screen.getByTestId("phase-badge")).toHaveTextContent("writing");
  });

  it("renders the connection status badge", async () => {
    renderPage();
    await screen.findByTestId("connection-status-badge");
  });
});
