import { describe, it, expect, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";

import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import { server } from "@/test/mocks/server";
import {
  mockConfigValues,
  mockConfigStatus,
  mockConfigSchema,
} from "@/test/mocks/handlers";
import { ConfigPage } from "./ConfigPage";

const API_BASE = "http://localhost:8080";

interface RenderOptions {
  reloadFn?: () => void;
  pollIntervalMs?: number;
}

function renderPage(opts: RenderOptions = {}) {
  const queryClient = createTestQueryClient();
  const { reloadFn = vi.fn(), pollIntervalMs = 0 } = opts;
  return {
    reloadFn,
    ...render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={["/config"]}>
          <Routes>
            <Route
              path="/config"
              element={<ConfigPage reloadFn={reloadFn} pollIntervalMs={pollIntervalMs} />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    ),
  };
}

describe("ConfigPage", () => {
  it("renders a loading state initially", () => {
    renderPage();
    expect(screen.getByText(/loading/i)).toBeInTheDocument();
  });

  it("renders form fields based on schema after loading", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    expect(screen.getByText("gh_classic_token")).toBeInTheDocument();
    expect(screen.getByText("log_level")).toBeInTheDocument();
    expect(screen.queryByText("bot.enabled")).not.toBeInTheDocument();
    expect(screen.getByText("runner.claude_timeout")).toBeInTheDocument();
  });

  it("renders string field as text input", async () => {
    renderPage();
    const input = await screen.findByLabelText("gh_classic_token");
    expect(input).toHaveAttribute("type", "text");
    expect(input).toHaveValue("ghp_test123");
  });

  it("renders duration field as text input with nanoseconds converted to Go string", async () => {
    renderPage();
    // 1800000000000 ns = 30m
    const input = await screen.findByLabelText("runner.claude_timeout");
    expect(input).toHaveAttribute("type", "text");
    expect(input).toHaveValue("30m");
  });

  it("renders []string field as a list with add button", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // sandbox.cache_dirs is []string — the container has aria-label
    expect(screen.getByLabelText("sandbox.cache_dirs")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: /^add sandbox\.cache_dirs$/i })
    ).toBeInTheDocument();
  });

  it("marks required fields with an asterisk", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // The * span should be present for required fields
    const asterisks = screen.getAllByText("*");
    expect(asterisks.length).toBeGreaterThan(0);
    // gh_classic_token is a string field → uses label element
    const ghLabel = document.querySelector(`label[for="gh_classic_token"]`);
    expect(ghLabel?.textContent).toContain("*");
  });

  it("shows validation error when required field is empty", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    const tokenInput = screen.getByLabelText("gh_classic_token");
    await user.clear(tokenInput);

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(screen.getByText(/required/i)).toBeInTheDocument());
  });

  it("shows validation error for invalid duration format", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    const durationInput = screen.getByLabelText("runner.claude_timeout");
    await user.clear(durationInput);
    await user.type(durationInput, "not-a-duration");

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() =>
      expect(screen.getByText(/invalid duration/i)).toBeInTheDocument()
    );
  });

  it("shows restarting modal after successful submit", async () => {
    renderPage({ pollIntervalMs: 60000 }); // slow poll so modal stays visible
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(screen.getByText(/再起動中/i)).toBeInTheDocument());
  });

  it("polls and calls reloadFn when server restarts after being down", async () => {
    const mockReload = vi.fn();
    let serverDown = false;
    let downPollCount = 0;
    const DOWN_POLLS = 3;

    server.use(
      http.post(`${API_BASE}/api/config`, () => {
        serverDown = true;
        downPollCount = 0;
        return HttpResponse.json({ status: "ok", restarting: true });
      }),
      http.get(`${API_BASE}/api/config/status`, () => {
        if (serverDown) {
          downPollCount++;
          if (downPollCount > DOWN_POLLS) {
            serverDown = false;
          } else {
            return HttpResponse.error();
          }
        }
        return HttpResponse.json(mockConfigStatus);
      })
    );

    renderPage({ reloadFn: mockReload, pollIntervalMs: 0 });
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(mockReload).toHaveBeenCalled(), { timeout: 5000 });
  });

  it("shows rollback banner when last_rollback_at is recent", async () => {
    const recentTs = new Date(Date.now() - 2 * 60 * 1000).toISOString(); // 2 min ago
    server.use(
      http.get(`${API_BASE}/api/config/status`, () =>
        HttpResponse.json({
          last_rollback_at: recentTs,
          has_backup: true,
          pending: false,
        })
      )
    );

    renderPage();

    // AlertTitle renders as h5
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: /rollback/i })).toBeInTheDocument()
    );
  });

  it("does not show rollback banner when last_rollback_at is old", async () => {
    const oldTs = new Date(Date.now() - 10 * 60 * 1000).toISOString(); // 10 min ago
    server.use(
      http.get(`${API_BASE}/api/config/status`, () =>
        HttpResponse.json({ last_rollback_at: oldTs, has_backup: true, pending: false })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    expect(screen.queryByText(/rollback/i)).not.toBeInTheDocument();
  });

  it("does not show rollback banner when last_rollback_at is empty", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    expect(screen.queryByText(/rollback/i)).not.toBeInTheDocument();
  });

  it("shows error message when POST fails with 400", async () => {
    server.use(
      http.post(`${API_BASE}/api/config`, () =>
        HttpResponse.json(
          { error: "validation failed: field bad: invalid" },
          { status: 400 }
        )
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() =>
      expect(screen.getByText(/validation failed/i)).toBeInTheDocument()
    );
  });

  it("groups fields by TOML section with section headings", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // Group headings are h2 elements
    const headings = screen.getAllByRole("heading", { level: 2 });
    const headingTexts = headings.map((h) => h.textContent);
    expect(headingTexts).toContain("General");
    expect(headingTexts.some((t) => t?.toLowerCase().includes("bot"))).toBe(true);
    expect(headingTexts.some((t) => t?.toLowerCase().includes("runner"))).toBe(true);
  });

  it("can add items in []string field", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          "sandbox.cache_dirs": ["~/.cache"],
        })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // Should show existing item
    expect(screen.getByDisplayValue("~/.cache")).toBeInTheDocument();

    // Add new item
    await user.click(screen.getByRole("button", { name: /^add sandbox\.cache_dirs$/i }));
    // Should now have 2 items (find by exact aria-label pattern)
    const inputs = screen.getAllByRole("textbox", {
      name: (n) => /^sandbox\.cache_dirs\[\d+\]$/.test(n),
    });
    expect(inputs.length).toBe(2);
  });

  it("can remove items in []string field", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          "sandbox.cache_dirs": ["~/.cache", "~/.npm"],
        })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // Initially 2 items
    let inputs = screen.getAllByRole("textbox", {
      name: (n) => /^sandbox\.cache_dirs\[\d+\]$/.test(n),
    });
    expect(inputs.length).toBe(2);

    // Remove first item
    const removeButtons = screen.getAllByRole("button", {
      name: (n) => /^remove sandbox\.cache_dirs\[\d+\]$/.test(n),
    });
    await user.click(removeButtons[0]);
    inputs = screen.getAllByRole("textbox", {
      name: (n) => /^sandbox\.cache_dirs\[\d+\]$/.test(n),
    });
    expect(inputs.length).toBe(1);
  });

  it("sends correct payload when submitting", async () => {
    let capturedBody: unknown = null;
    server.use(
      http.post(`${API_BASE}/api/config`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ status: "ok", restarting: true });
      })
    );

    renderPage({ pollIntervalMs: 60000 });
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(capturedBody).not.toBeNull());

    const body = capturedBody as Record<string, unknown>;
    expect(body["gh_classic_token"]).toBe("ghp_test123");
    expect(body["log_level"]).toBe("info");
    expect(body["bot.enabled"]).toBeUndefined();
    // duration should be sent as string
    expect(typeof body["runner.claude_timeout"]).toBe("string");
    expect(body["runner.claude_timeout"]).toBe("30m");
  });

  it("groups general (top-level) fields under General section", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // gh_classic_token is a top-level key → General section
    expect(screen.getByRole("heading", { name: "General" })).toBeInTheDocument();
    // Sandbox section for sandbox.cache_dirs
    expect(screen.getByRole("heading", { name: "Sandbox" })).toBeInTheDocument();
  });

  it("uses schema default as placeholder for string fields", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // log_level has default "info" → placeholder should be "info"
    const logInput = screen.getByLabelText("log_level");
    expect(logInput).toHaveAttribute("placeholder", "info");
  });
});

describe("DefaultChip", () => {
  it("shows default chip for bool field", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // runner.pool_enabled has default: false
    expect(screen.getByText("default: false")).toBeInTheDocument();
  });

  it("shows default chip for duration field as human-readable Go string", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // runner.claude_timeout default: 1800000000000 ns = 30m
    expect(screen.getByText("default: 30m")).toBeInTheDocument();
  });

  it("shows default chip for int field", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // runner.max_concurrent_runs has default: 3
    expect(screen.getByText("default: 3")).toBeInTheDocument();
  });

  it("shows default chip for []string field with default", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // bot.mention_aliases has default: ["symphony"]
    expect(screen.getByText("default: [symphony]")).toBeInTheDocument();
  });

  it("shows default chip for string field with default", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // log_level has default: "info"
    expect(screen.getByText("default: info")).toBeInTheDocument();
  });

  it("shows default chip for map[string]string field", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // bot.models: { opus: "claude-opus-4-7", sonnet: "claude-sonnet-4-6" }
    // formatted: "{opus: claude-opus-4-7, sonnet: claude-sonnet-4-6}" (49 chars, no truncation)
    expect(
      screen.getByText("default: {opus: claude-opus-4-7, sonnet: claude-sonnet-4-6}")
    ).toBeInTheDocument();
  });

  it("does not show chip for field with no default", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // gh_classic_token has no default — its label should not contain "default:"
    const ghLabel = document.querySelector(`label[for="gh_classic_token"]`);
    expect(ghLabel?.textContent).not.toMatch(/default:/);
  });

  it("does not show chip for []string field with no default", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    // sandbox.cache_dirs has no default
    const container = screen.getByLabelText("sandbox.cache_dirs");
    // Walk up to the field wrapper and check no chip
    const wrapper = container.closest(".space-y-1");
    expect(wrapper?.textContent).not.toMatch(/default:/);
  });

  it("truncates long map default and shows full value in title attribute", async () => {
    server.use(
      http.get(`${API_BASE}/api/config/schema`, () =>
        HttpResponse.json({
          ...mockConfigSchema,
          "bot.models": {
            type: "map[string]string",
            default: {
              opus: "claude-opus-4-7-very-long-name",
              sonnet: "claude-sonnet-4-6-very-long-name",
              haiku: "claude-haiku-4-5-very-long-name",
            },
            description: "Model mapping.",
          },
        })
      )
    );
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          "bot.models": {
            opus: "claude-opus-4-7-very-long-name",
            sonnet: "claude-sonnet-4-6-very-long-name",
            haiku: "claude-haiku-4-5-very-long-name",
          },
        })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // The chip text should be truncated (ends with …)
    const chip = screen.getByTitle(/opus: claude-opus-4-7-very-long-name/);
    expect(chip).toBeInTheDocument();
    // The visible text should end with "…"
    expect(chip.textContent).toMatch(/…$/);
  });

  it("shows both required * and default chip on the same field", async () => {
    server.use(
      http.get(`${API_BASE}/api/config/schema`, () =>
        HttpResponse.json({
          ...mockConfigSchema,
          "test.req_with_default": {
            type: "string",
            required: true,
            default: "mydefault",
            description: "Field with both required and default.",
          },
        })
      )
    );
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({ ...mockConfigValues, "test.req_with_default": "mydefault" })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // The label should have the required * inside it
    const label = document.querySelector(`label[for="test.req_with_default"]`);
    expect(label).not.toBeNull();
    expect(label?.querySelector(".text-red-500")?.textContent).toBe("*");

    // The default chip is a sibling of the label in the flex container
    const chipContainer = label?.closest(".flex.items-center");
    expect(chipContainer?.textContent).toContain("default: mydefault");
  });
});

describe("Projects section", () => {
  it("renders the Projects section heading", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    expect(screen.getByRole("heading", { name: "Projects" })).toBeInTheDocument();
  });

  it("shows empty projects list with add button when no projects configured", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: /^add project$/i })).toBeInTheDocument();
    // No project cards initially
    expect(screen.queryByLabelText(/project-card-/)).not.toBeInTheDocument();
  });

  it("shows existing projects from config values", async () => {
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          projects: [
            {
              project_url: "https://github.com/orgs/acme/projects/1",
              board_issue_url: "https://github.com/acme/repo/issues/5",
              repos: ["acme/repo"],
            },
          ],
        })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    expect(
      screen.getByDisplayValue("https://github.com/orgs/acme/projects/1")
    ).toBeInTheDocument();
    expect(
      screen.getByDisplayValue("https://github.com/acme/repo/issues/5")
    ).toBeInTheDocument();
    expect(screen.getByDisplayValue("acme/repo")).toBeInTheDocument();
  });

  it("can add a new project entry", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /^add project$/i }));

    expect(screen.getByLabelText("projects[0].project_url")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /delete project 0/i })).toBeInTheDocument();
  });

  it("can delete a project entry", async () => {
    const user = userEvent.setup();
    server.use(
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          projects: [
            { project_url: "https://github.com/orgs/acme/projects/1" },
            { project_url: "https://github.com/orgs/acme/projects/2" },
          ],
        })
      )
    );

    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // Two project cards should be visible
    expect(screen.getByLabelText("projects[0].project_url")).toBeInTheDocument();
    expect(screen.getByLabelText("projects[1].project_url")).toBeInTheDocument();

    // Delete the first
    await user.click(screen.getByRole("button", { name: /delete project 0/i }));

    // Only one project remains
    expect(screen.queryByLabelText("projects[1].project_url")).not.toBeInTheDocument();
    expect(screen.getByLabelText("projects[0].project_url")).toBeInTheDocument();
  });

  it("shows validation error for empty project_url on submit", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // Add a project with empty URL
    await user.click(screen.getByRole("button", { name: /^add project$/i }));

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() =>
      expect(screen.getByText(/project_url は必須/i)).toBeInTheDocument()
    );
  });

  it("includes projects in the POST payload on submit", async () => {
    let capturedBody: unknown = null;
    server.use(
      http.post(`${API_BASE}/api/config`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ status: "ok", restarting: true });
      }),
      http.get(`${API_BASE}/api/config`, () =>
        HttpResponse.json({
          ...mockConfigValues,
          projects: [
            {
              project_url: "https://github.com/orgs/acme/projects/1",
              board_issue_url: "https://github.com/acme/repo/issues/5",
              repos: ["acme/repo"],
            },
          ],
        })
      )
    );

    renderPage({ pollIntervalMs: 60000 });
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(capturedBody).not.toBeNull());

    const body = capturedBody as Record<string, unknown>;
    expect(Array.isArray(body["projects"])).toBe(true);
    const proj = (body["projects"] as Record<string, unknown>[])[0];
    expect(proj.project_url).toBe("https://github.com/orgs/acme/projects/1");
    expect(proj.board_issue_url).toBe("https://github.com/acme/repo/issues/5");
    expect(proj.repos).toEqual(["acme/repo"]);
  });

  it("does not include 'projects' key in payload when no projects", async () => {
    let capturedBody: unknown = null;
    server.use(
      http.post(`${API_BASE}/api/config`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({ status: "ok", restarting: true });
      })
    );

    renderPage({ pollIntervalMs: 60000 });
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: /^反映$/i }));

    await waitFor(() => expect(capturedBody).not.toBeNull());

    const body = capturedBody as Record<string, unknown>;
    expect(body["projects"]).toBeUndefined();
  });

  it("can edit project_url field", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /^add project$/i }));
    const urlInput = screen.getByLabelText("projects[0].project_url");
    await user.type(urlInput, "https://github.com/orgs/acme/projects/1");
    expect(urlInput).toHaveValue("https://github.com/orgs/acme/projects/1");
  });

  it("can add repos to a project", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /^add project$/i }));
    await user.click(screen.getByRole("button", { name: /^add projects\[0\]\.repos$/i }));

    const repoInput = screen.getByRole("textbox", {
      name: /projects\[0\]\.repos\[0\]/i,
    });
    expect(repoInput).toBeInTheDocument();
  });
});

describe("Add Project from URL", () => {
  it("renders the 'URL から追加' button", async () => {
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());
    expect(
      screen.getByRole("button", { name: /add project from url/i })
    ).toBeInTheDocument();
  });

  it("opens the add-project modal when the button is clicked", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /add project from url/i }));

    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(screen.getByLabelText("add-project-url")).toBeInTheDocument();
  });

  it("closes the modal when キャンセル is clicked", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /add project from url/i }));
    expect(screen.getByRole("dialog")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /キャンセル/i }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("calls POST /api/config/projects and adds project to list on success", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    // Open modal
    await user.click(screen.getByRole("button", { name: /add project from url/i }));

    // Type URL
    const urlInput = screen.getByLabelText("add-project-url");
    await user.type(urlInput, "https://github.com/orgs/myorg/projects/1");

    // Submit
    await user.click(screen.getByRole("button", { name: /^追加$/i }));

    // Modal should close and project should appear in list
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(
      screen.getByDisplayValue("https://github.com/orgs/myorg/projects/1")
    ).toBeInTheDocument();
  });

  it("shows an error when POST /api/config/projects fails", async () => {
    server.use(
      http.post(`${API_BASE}/api/config/projects`, () =>
        HttpResponse.json({ error: "project_id already exists" }, { status: 409 })
      )
    );

    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /add project from url/i }));
    const urlInput = screen.getByLabelText("add-project-url");
    await user.type(urlInput, "https://github.com/orgs/myorg/projects/1");
    await user.click(screen.getByRole("button", { name: /^追加$/i }));

    // Error shown inside modal
    await waitFor(() => expect(screen.getByRole("dialog")).toBeInTheDocument());
    expect(screen.getByRole("dialog").textContent).toMatch(/project_id already exists/i);
  });

  it("disables submit button when URL is empty", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /add project from url/i }));

    const submitBtn = screen.getByRole("button", { name: /^追加$/i });
    expect(submitBtn).toBeDisabled();
  });

  it("sends the correct URL in the request body", async () => {
    let capturedBody: unknown = null;
    server.use(
      http.post(`${API_BASE}/api/config/projects`, async ({ request }) => {
        capturedBody = await request.json();
        return HttpResponse.json({
          status: "ok",
          project: {
            project_url: "https://github.com/orgs/myorg/projects/1",
            project_id: "PVT_kwHO_NEW",
            status_field_id: "PVTSSF_new",
          },
        });
      })
    );

    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.queryByText(/loading/i)).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: /add project from url/i }));
    const urlInput = screen.getByLabelText("add-project-url");
    await user.type(urlInput, "https://github.com/orgs/myorg/projects/1");
    await user.click(screen.getByRole("button", { name: /^追加$/i }));

    await waitFor(() => expect(capturedBody).not.toBeNull());
    expect((capturedBody as Record<string, unknown>)["project_url"]).toBe(
      "https://github.com/orgs/myorg/projects/1"
    );
  });
});
