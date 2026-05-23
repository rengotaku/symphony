import { describe, it, expect } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import { mockIssueDetail, mockContextDocsList } from "@/test/mocks/handlers";
import { IssueDetailPage } from "./IssueDetailPage";

const API_BASE = "http://localhost:8080";

function renderPage(path: string) {
  const queryClient = createTestQueryClient();
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/issues/:owner/:repo/:number" element={<IssueDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

const API_BASE_HISTORY = "http://localhost:8080";

function useDetailWithItemId(itemId = "PVTI_1") {
  server.use(
    http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, ({ params }) => {
      const { owner, repo, number } = params;
      const match = mockIssueDetail.summary;
      if (
        String(owner) !== match.owner ||
        String(repo) !== match.repo ||
        String(number) !== String(match.number)
      ) {
        return HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "issue not tracked" } },
          { status: 404 }
        );
      }
      return HttpResponse.json({
        ...mockIssueDetail,
        summary: { ...match, item_id: itemId },
      });
    })
  );
}

describe("IssueDetailPage", () => {
  it("renders summary, worktrees, and events for the issue", async () => {
    renderPage("/issues/rengotaku/symphony/165");

    // Branch text only renders after the API resolves; awaiting it
    // guarantees the rest of the data has been hydrated before we
    // scope synchronous getByText assertions below.
    expect(await screen.findByText("feat/issue-165-abc")).toBeInTheDocument();
    expect(
      screen.getByText("https://github.com/rengotaku/symphony/issues/165")
    ).toBeInTheDocument();
    expect(screen.getByText("rengotaku/symphony#165")).toBeInTheDocument();
    expect(screen.getByText("bot.dispatch.replied")).toBeInTheDocument();
    expect(screen.getByText("bot.dispatch.received")).toBeInTheDocument();
  });

  describe("ContextDocsSection", () => {
    it("shows View files link when context docs exist", async () => {
      renderPage("/issues/rengotaku/symphony/165");

      const link = await screen.findByRole("link", { name: "View files →" });
      expect(link).toBeInTheDocument();
      expect(link).toHaveAttribute("href", "/issues/rengotaku/symphony/165/context");
    });

    it("shows the context dir path", async () => {
      renderPage("/issues/rengotaku/symphony/165");

      expect(await screen.findByText(mockContextDocsList.dir)).toBeInTheDocument();
    });

    it("shows 未生成 when context docs do not exist", async () => {
      server.use(
        http.get(`${API_BASE}/api/issues/:owner/:repo/:number/context`, () =>
          HttpResponse.json({
            dir: "/home/user/.symphony/context/rengotaku/symphony/165",
            exists: false,
            files: [],
          })
        )
      );
      renderPage("/issues/rengotaku/symphony/165");

      expect(await screen.findByText(/未生成/)).toBeInTheDocument();
      expect(screen.queryByRole("link", { name: "View files →" })).toBeNull();
    });
  });

  describe("PullRequestSection", () => {
    it("shows PR number and link when pr_number > 0", async () => {
      renderPage("/issues/rengotaku/symphony/165");

      // mockIssues[0] has pr_number=42 and pr_url=".../pull/42"
      const link = await screen.findByRole("link", { name: /#42/ });
      expect(link).toBeInTheDocument();
      expect(link).toHaveAttribute(
        "href",
        "https://github.com/rengotaku/symphony/pull/42"
      );
    });

    it("shows 'PR 未作成' when pr_number is 0", async () => {
      server.use(
        http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, () =>
          HttpResponse.json({
            ...mockIssueDetail,
            summary: { ...mockIssueDetail.summary, pr_number: 0, pr_url: "" },
          })
        )
      );
      renderPage("/issues/rengotaku/symphony/165");

      expect(await screen.findByText("PR 未作成")).toBeInTheDocument();
      expect(screen.queryByRole("link", { name: /#\d+/ })).toBeNull();
    });
  });

  it("shows the 404 error UI when the issue is not tracked", async () => {
    server.use(
      http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, () =>
        HttpResponse.json(
          { error: { code: "NOT_FOUND", message: "issue not tracked" } },
          { status: 404 }
        )
      )
    );
    renderPage("/issues/owner/repo/999");
    expect(await screen.findByText(/取得に失敗しました/i)).toBeInTheDocument();
  });

  describe("PastRunsSection", () => {
    it("shows 'No past runs yet.' when item_id is absent", async () => {
      renderPage("/issues/rengotaku/symphony/165");
      // default mock has no item_id, so PastRunsSection renders the no-item empty state
      expect(await screen.findByText("feat/issue-165-abc")).toBeInTheDocument();
      expect(await screen.findByText("No past runs yet.")).toBeInTheDocument();
    });

    it("shows 'No past runs yet.' when history returns 0 rows", async () => {
      useDetailWithItemId("PVTI_1");
      // default history handler returns 0 rows
      renderPage("/issues/rengotaku/symphony/165");
      expect(await screen.findByText("feat/issue-165-abc")).toBeInTheDocument();
      expect(await screen.findByText("No past runs yet.")).toBeInTheDocument();
    });

    it("renders past run rows and shows count in heading", async () => {
      useDetailWithItemId("PVTI_1");
      server.use(
        http.get(`${API_BASE_HISTORY}/api/metrics/:itemId/history`, () =>
          HttpResponse.json({
            data: [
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
            ],
            meta: { impl_count: 1, qa_count: 1, truncated: false },
          })
        )
      );
      renderPage("/issues/rengotaku/symphony/165");
      expect(await screen.findByText("Past runs (2)")).toBeInTheDocument();
      const links = screen.getAllByRole("link", { name: "View logs" });
      expect(links).toHaveLength(2);
    });

    it("shows truncated banner when meta.truncated is true", async () => {
      useDetailWithItemId("PVTI_1");
      server.use(
        http.get(`${API_BASE_HISTORY}/api/metrics/:itemId/history`, () =>
          HttpResponse.json({
            data: [],
            meta: { impl_count: 0, qa_count: 0, truncated: true },
          })
        )
      );
      renderPage("/issues/rengotaku/symphony/165");
      expect(await screen.findByText(/showing first 100/i)).toBeInTheDocument();
    });
  });

  describe("EventsTimeline — consecutive duplicate grouping", () => {
    const skipEvents = [
      {
        id: 5,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T12:00:04Z",
      },
      {
        id: 4,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T11:00:03Z",
      },
      {
        id: 3,
        event: "bot.tasks.skip",
        actor: "system",
        comment_id: 0,
        body: "",
        at: "2026-05-18T10:00:02Z",
      },
      {
        id: 2,
        event: "bot.dispatch.replied",
        actor: "bot",
        comment_id: 999,
        body: "ok",
        at: "2026-05-18T10:00:01Z",
      },
      {
        id: 1,
        event: "bot.dispatch.received",
        actor: "user:alice",
        comment_id: 998,
        body: "?",
        at: "2026-05-18T10:00:00Z",
      },
    ];

    function useDetailWithSkipEvents() {
      server.use(
        http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, () =>
          HttpResponse.json({ ...mockIssueDetail, events: skipEvents })
        )
      );
    }

    it("shows grouped row collapsed by default with × N count", async () => {
      useDetailWithSkipEvents();
      renderPage("/issues/rengotaku/symphony/165");

      expect(await screen.findByText("× 3")).toBeInTheDocument();
      expect(
        screen.getByRole("button", { name: /bot\.tasks\.skip/i })
      ).toBeInTheDocument();
      expect(screen.queryByLabelText("展開されたイベント一覧")).not.toBeInTheDocument();
    });

    it("shows the time range on the grouped row", async () => {
      useDetailWithSkipEvents();
      renderPage("/issues/rengotaku/symphony/165");

      await screen.findByText("× 3");
      // oldest event (id=3) 〜 newest event (id=5)
      expect(screen.getByText(/10:00:02.*〜.*12:00:04/)).toBeInTheDocument();
    });

    it("expands individual events on click", async () => {
      useDetailWithSkipEvents();
      renderPage("/issues/rengotaku/symphony/165");

      const button = await screen.findByRole("button", { name: /bot\.tasks\.skip/i });
      expect(screen.queryByLabelText("展開されたイベント一覧")).not.toBeInTheDocument();

      await userEvent.click(button);

      const list = screen.getByLabelText("展開されたイベント一覧");
      expect(list).toBeInTheDocument();
      expect(list).toHaveTextContent("#5");
      expect(list).toHaveTextContent("#4");
      expect(list).toHaveTextContent("#3");
    });

    it("collapses back when clicked again", async () => {
      useDetailWithSkipEvents();
      renderPage("/issues/rengotaku/symphony/165");

      const button = await screen.findByRole("button", { name: /bot\.tasks\.skip/i });
      await userEvent.click(button);
      expect(screen.getByLabelText("展開されたイベント一覧")).toBeInTheDocument();

      await userEvent.click(button);
      expect(screen.queryByLabelText("展開されたイベント一覧")).not.toBeInTheDocument();
    });

    it("still renders non-grouped events as individual rows", async () => {
      useDetailWithSkipEvents();
      renderPage("/issues/rengotaku/symphony/165");

      await screen.findByText("× 3");
      expect(screen.getByText("bot.dispatch.replied")).toBeInTheDocument();
      expect(screen.getByText("bot.dispatch.received")).toBeInTheDocument();
    });
  });

  describe("EventRow — toggle behavior", () => {
    it("collapses body by default — event name visible but body hidden", async () => {
      renderPage("/issues/rengotaku/symphony/165");
      await screen.findByText("bot.dispatch.replied");
      // body "ok" should not be in the document until expanded
      expect(screen.queryByText("ok")).not.toBeInTheDocument();
    });

    it("renders as button when ev.body is non-empty", async () => {
      renderPage("/issues/rengotaku/symphony/165");
      const button = await screen.findByRole("button", {
        name: /bot\.dispatch\.replied/i,
      });
      expect(button).toBeInTheDocument();
      expect(button).toHaveAttribute("aria-expanded", "false");
    });

    it("expands body on click and updates aria-expanded", async () => {
      renderPage("/issues/rengotaku/symphony/165");
      const button = await screen.findByRole("button", {
        name: /bot\.dispatch\.replied/i,
      });
      await userEvent.click(button);
      expect(screen.getByText("ok")).toBeInTheDocument();
      expect(button).toHaveAttribute("aria-expanded", "true");
    });

    it("collapses body back when clicked again", async () => {
      renderPage("/issues/rengotaku/symphony/165");
      const button = await screen.findByRole("button", {
        name: /bot\.dispatch\.replied/i,
      });
      await userEvent.click(button);
      expect(screen.getByText("ok")).toBeInTheDocument();
      await userEvent.click(button);
      expect(screen.queryByText("ok")).not.toBeInTheDocument();
    });

    it("renders as div (not button) when ev.body is empty", async () => {
      server.use(
        http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, () =>
          HttpResponse.json({
            ...mockIssueDetail,
            events: [
              {
                id: 1,
                event: "status.transition",
                actor: "system",
                comment_id: 0,
                body: "",
                at: "2026-05-18T10:00:00Z",
              },
            ],
          })
        )
      );
      renderPage("/issues/rengotaku/symphony/165");
      await screen.findByText("status.transition");
      expect(
        screen.queryByRole("button", { name: /status\.transition/i })
      ).not.toBeInTheDocument();
    });
  });
});
