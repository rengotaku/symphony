import { http, HttpResponse } from "msw";

const API_BASE = "http://localhost:8080";

interface MockMetric {
  item_id: string;
  issue_url: string;
  repo: string;
  issue_kind: string;
  model: string;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  duration_sec: number;
  exit_code: number;
  status: string;
  started_at: string;
  finished_at: string;
  worktree_path: string;
}

export const mockMetrics: MockMetric[] = [
  {
    item_id: "PVTI_1",
    issue_url: "https://github.com/rengotaku/symphony/issues/9",
    repo: "rengotaku/symphony",
    issue_kind: "feature",
    model: "claude-sonnet-4-6",
    input_tokens: 12345,
    output_tokens: 678,
    cache_read: 0,
    cache_write: 4096,
    duration_sec: 75,
    exit_code: 0,
    status: "In review",
    started_at: "2026-05-12T10:00:00Z",
    finished_at: "2026-05-12T10:01:15Z",
    worktree_path: "/home/u/Workspace/symphony/symphony--feat-issue-9-abc123",
  },
  {
    item_id: "PVTI_2",
    issue_url: "https://github.com/rengotaku/symphony/issues/8",
    repo: "rengotaku/symphony",
    issue_kind: "bug",
    model: "claude-sonnet-4-6",
    input_tokens: 9876,
    output_tokens: 543,
    cache_read: 1024,
    cache_write: 2048,
    duration_sec: 30,
    exit_code: 1,
    status: "Failed",
    started_at: "2026-05-11T09:00:00Z",
    finished_at: "2026-05-11T09:00:30Z",
    worktree_path: "",
  },
];

interface MockAggRow {
  key: string;
  runs: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
}

export const mockAggregates: Record<"day" | "model" | "repo", MockAggRow[]> = {
  day: [
    {
      key: "2026-05-10",
      runs: 1,
      input_tokens: 1000,
      output_tokens: 200,
      cache_read: 100,
      cache_write: 50,
    },
    {
      key: "2026-05-11",
      runs: 2,
      input_tokens: 2500,
      output_tokens: 450,
      cache_read: 300,
      cache_write: 80,
    },
    {
      key: "2026-05-12",
      runs: 3,
      input_tokens: 4000,
      output_tokens: 900,
      cache_read: 1100,
      cache_write: 220,
    },
  ],
  model: [
    {
      key: "claude-sonnet-4-6",
      runs: 4,
      input_tokens: 6000,
      output_tokens: 1200,
      cache_read: 1400,
      cache_write: 300,
    },
    {
      key: "claude-opus-4-7",
      runs: 2,
      input_tokens: 1500,
      output_tokens: 350,
      cache_read: 100,
      cache_write: 50,
    },
  ],
  repo: [
    {
      key: "rengotaku/symphony",
      runs: 6,
      input_tokens: 7500,
      output_tokens: 1550,
      cache_read: 1500,
      cache_write: 350,
    },
  ],
};

function aggregateRows(groupBy: "day" | "model" | "repo"): MockAggRow[] {
  return mockAggregates[groupBy];
}

function applyFilters(
  rows: MockMetric[],
  url: URL
): { filtered: MockMetric[]; limit: number; offset: number; total: number } {
  const repo = url.searchParams.get("repo") ?? "";
  const kind = url.searchParams.get("issue_kind") ?? "";
  const model = url.searchParams.get("model") ?? "";
  const limit = Number(url.searchParams.get("limit") ?? 50);
  const offset = Number(url.searchParams.get("offset") ?? 0);
  const filtered = rows.filter((row) => {
    if (repo && row.repo !== repo) return false;
    if (kind && row.issue_kind !== kind) return false;
    if (model && row.model !== model) return false;
    return true;
  });
  const slice = filtered.slice(offset, offset + limit);
  return { filtered: slice, limit, offset, total: filtered.length };
}

export interface MockActiveRun {
  run_id: string;
  item_id: string;
  kind: string;
  started_at: string;
  log_file: string;
  log_modified_at: string;
}

export const mockActiveRuns: MockActiveRun[] = [
  {
    run_id: "PVTI_abc-1778444770",
    item_id: "PVTI_abc",
    kind: "flow",
    started_at: "2026-05-13T07:26:10Z",
    log_file: "/home/u/.config/symphony/logs/PVTI_abc-1778444770.log",
    log_modified_at: "2026-05-13T07:29:40Z",
  },
];

export const mockHeartbeat = {
  ts: "2026-05-13T07:29:00Z",
  elapsed_min: 5,
  modified: 2,
  tools: 12,
  last_tool: "Bash",
  api: 4,
  phase: "writing",
};

export interface MockWorktree {
  repo: string;
  owner?: string;
  path: string;
  branch: string;
  head: string;
  created_at: string;
  origin?: string;
}

export const mockWorktrees: MockWorktree[] = [
  {
    repo: "symphony",
    owner: "rengotaku",
    path: "/home/u/Workspace/symphony/main",
    branch: "main",
    head: "deadbeef0000000000000000000000000000feed",
    created_at: "2026-05-01T08:00:00Z",
    origin: "",
  },
  {
    repo: "symphony",
    owner: "rengotaku",
    path: "/home/u/Workspace/symphony/symphony--feat-issue-9-abc123",
    branch: "feat/issue-9-abc123",
    head: "cafebabe0000000000000000000000000000beef",
    created_at: "2026-05-10T12:34:00Z",
    origin: "daemon",
  },
];

export interface MockIssueSummary {
  thread_key: string;
  owner: string;
  repo: string;
  number: number;
  last_seen_status: string;
  last_response_at: string;
  updated_at: string;
  session_id: string;
  total_input_tokens: number;
  total_output_tokens: number;
  qa_input_tokens?: number;
  qa_output_tokens?: number;
  impl_input_tokens?: number;
  impl_output_tokens?: number;
  last_action_at: string;
  item_id?: string;
  pr_number: number;
  pr_url: string;
}

export const mockIssues: MockIssueSummary[] = [
  {
    thread_key: "rengotaku/symphony#165",
    owner: "rengotaku",
    repo: "symphony",
    number: 165,
    last_seen_status: "9df55632",
    last_response_at: "2026-05-18T10:00:00Z",
    updated_at: "2026-05-18T10:00:00Z",
    session_id: "sess-165",
    total_input_tokens: 12345,
    total_output_tokens: 678,
    last_action_at: "2026-05-18T10:00:02Z",
    pr_number: 42,
    pr_url: "https://github.com/rengotaku/symphony/pull/42",
  },
];

export const mockIssueDetail = {
  summary: mockIssues[0],
  worktrees: [
    {
      path: "/home/u/Workspace/symphony/symphony--feat-issue-165-abc",
      branch: "feat/issue-165-abc",
      head: "1234567890abcdef0000000000000000beefcafe",
      session_id: "sess-wt-165",
      created_at: "2026-05-15T09:00:00Z",
    },
  ],
  events: [
    {
      id: 2,
      event: "bot.dispatch.replied",
      actor: "bot",
      comment_id: 999,
      body: "ok",
      at: "2026-05-18T10:00:02Z",
    },
    {
      id: 1,
      event: "bot.dispatch.received",
      actor: "user:alice",
      comment_id: 998,
      body: "?",
      at: "2026-05-18T10:00:00Z",
    },
  ],
  meta: { events_truncated: false },
};

export const mockConfigSchema = {
  gh_classic_token: {
    type: "string",
    required: true,
    env_var: "GH_CLASSIC_TOKEN",
    description: "GitHub Classic PAT.",
  },
  log_level: {
    type: "string",
    default: "info",
    env_var: "LOG_LEVEL",
    description: "Log level.",
  },
  "bot.interval": {
    type: "duration",
    default: 60000000000,
    env_var: "SYMPHONY_BOT_POLL_INTERVAL",
    description: "How often the bot poller fetches project items.",
  },
  "runner.claude_timeout": {
    type: "duration",
    default: 1800000000000,
    env_var: "SYMPHONY_RUNNER_CLAUDE_TIMEOUT",
    description: "Hard wall-clock deadline.",
  },
  "sandbox.cache_dirs": {
    type: "[]string",
    description: "Cache dirs.",
  },
  "runner.max_concurrent_runs": {
    type: "int",
    default: 3,
    description: "Max concurrent runs.",
  },
  "bot.models": {
    type: "map[string]string",
    default: { opus: "claude-opus-4-7", sonnet: "claude-sonnet-4-6" },
    description: "Model mapping.",
  },
  "bot.mention_aliases": {
    type: "[]string",
    default: ["symphony"],
    description: "Mention aliases.",
  },
  "runner.pool_enabled": {
    type: "bool",
    default: false,
    env_var: "SYMPHONY_POOL_ENABLED",
    description: "Gates the dispatcher's pool path.",
  },
};

export const mockConfigValues = {
  gh_classic_token: "ghp_test123",
  log_level: "info",
  "runner.claude_timeout": 1800000000000,
  "sandbox.cache_dirs": [],
  "runner.max_concurrent_runs": 3,
  "bot.models": { opus: "claude-opus-4-7", sonnet: "claude-sonnet-4-6" },
  "bot.mention_aliases": ["symphony"],
  projects: [] as unknown[],
};

export const mockConfigStatus = {
  last_rollback_at: "",
  has_backup: false,
  pending: false,
};

export interface MockGCCandidate {
  path: string;
  branch: string;
  thread_key: string;
  badge: "safe" | "stale" | "GC候補" | "保護";
  reason: string;
}

export const mockGCCandidates: MockGCCandidate[] = [
  {
    path: "/home/u/Workspace/symphony/symphony--feat-issue-9-abc123",
    branch: "feat/issue-9-abc123",
    thread_key: "rengotaku/symphony#9",
    badge: "GC候補",
    reason: "dry_run",
  },
];

export const mockGCHistory = [
  {
    ts: "2026-06-01T10:00:00Z",
    op: "worktree.gc_skipped",
    target_repo: "rengotaku/symphony",
    target_number: 9,
    attrs: '{"reason":"dry_run"}',
  },
];

export const handlers = [
  http.get(`${API_BASE}/api/buildinfo`, () =>
    HttpResponse.json({ commit: "dev", built_at: "", version: "dev" })
  ),

  http.get(`${API_BASE}/api/docs`, () => HttpResponse.json(mockDocsTree)),

  http.get(`${API_BASE}/api/docs/file`, ({ request }) => {
    const url = new URL(request.url);
    const path = url.searchParams.get("path") ?? "";
    const content = mockDocFileContents[path];
    if (content === undefined) {
      return HttpResponse.json(
        { error: { code: "NOT_FOUND", message: "file not found" } },
        { status: 404 }
      );
    }
    return HttpResponse.json({ path, content });
  }),

  http.get(`${API_BASE}/api/config/schema`, () => HttpResponse.json(mockConfigSchema)),

  http.get(`${API_BASE}/api/config`, () => HttpResponse.json(mockConfigValues)),

  http.get(`${API_BASE}/api/config/status`, () => HttpResponse.json(mockConfigStatus)),

  http.post(`${API_BASE}/api/config`, () =>
    HttpResponse.json({ status: "ok", restarting: true })
  ),

  http.post(`${API_BASE}/api/config/projects`, () =>
    HttpResponse.json({
      status: "ok",
      project: {
        project_url: "https://github.com/orgs/myorg/projects/1",
        project_id: "PVT_kwHO_TEST123",
        status_field_id: "PVTSSF_field1",
      },
    })
  ),

  http.get(`${API_BASE}/api/runs`, () => HttpResponse.json({ data: mockActiveRuns })),

  http.get(`${API_BASE}/api/worktrees`, ({ request }) => {
    const url = new URL(request.url);
    const repo = url.searchParams.get("repo") ?? "";
    const rows = repo
      ? mockWorktrees.filter((w) => w.repo === repo.split("/").pop())
      : mockWorktrees;
    return HttpResponse.json({ data: rows });
  }),

  http.post(`${API_BASE}/api/worktrees/clone`, async ({ request }) => {
    const body = (await request.json()) as { repo?: string };
    if (!body.repo) {
      return HttpResponse.json(
        { error: { code: "INVALID_BODY", message: "repo is required" } },
        { status: 400 }
      );
    }
    return HttpResponse.json(
      { data: { repo: body.repo, path: `/home/u/Workspace/symphony/main` } },
      { status: 201 }
    );
  }),

  http.post(`${API_BASE}/api/worktrees`, async ({ request }) => {
    const body = (await request.json()) as { issue_url?: string };
    if (!body.issue_url) {
      return HttpResponse.json(
        { error: { code: "INVALID_BODY", message: "issue_url is required" } },
        { status: 400 }
      );
    }
    return HttpResponse.json(
      {
        data: {
          path: "/home/u/Workspace/symphony/symphony--feat-issue-42-abc123",
          branch: "feat/issue-42-abc123",
        },
      },
      { status: 201 }
    );
  }),

  http.delete(`${API_BASE}/api/worktrees`, () => new HttpResponse(null, { status: 204 })),

  http.get(`${API_BASE}/api/runs/:runId/heartbeat`, ({ params }) => {
    if (params.runId === "missing") {
      return HttpResponse.json(
        { error: { code: "NOT_FOUND", message: "no heartbeat recorded yet" } },
        { status: 404 }
      );
    }
    return HttpResponse.json({ data: mockHeartbeat });
  }),

  http.get(`${API_BASE}/api/metrics`, ({ request }) => {
    const url = new URL(request.url);
    const { filtered, limit, offset, total } = applyFilters(mockMetrics, url);
    return HttpResponse.json({
      data: filtered,
      meta: { total, limit, offset },
    });
  }),

  http.get(`${API_BASE}/api/metrics/aggregate`, ({ request }) => {
    const url = new URL(request.url);
    const groupBy = url.searchParams.get("groupBy") ?? "day";
    if (groupBy !== "day" && groupBy !== "model" && groupBy !== "repo") {
      return HttpResponse.json(
        {
          error: {
            code: "INVALID_PARAM",
            message: "groupBy must be one of: day, model, repo",
          },
        },
        { status: 400 }
      );
    }
    const from = url.searchParams.get("from") ?? "";
    const to = url.searchParams.get("to") ?? "";
    const rows = aggregateRows(groupBy as "day" | "model" | "repo");
    return HttpResponse.json({
      data: rows,
      meta: { groupBy, from, to },
    });
  }),

  http.get(`${API_BASE}/api/metrics/:itemId`, ({ params }) => {
    const row = mockMetrics.find((m) => m.item_id === params.itemId);
    if (!row) {
      return HttpResponse.json(
        { error: { code: "NOT_FOUND", message: "metric not found" } },
        { status: 404 }
      );
    }
    return HttpResponse.json({
      data: { ...row, log_file: `~/.config/symphony/logs/${row.item_id}.log` },
    });
  }),

  // #123 item history endpoint — returns empty by default; tests override per-scenario.
  http.get(`${API_BASE}/api/metrics/:itemId/history`, () =>
    HttpResponse.json({
      data: [],
      meta: { impl_count: 0, qa_count: 0, truncated: false },
    })
  ),

  http.get(`${API_BASE}/api/sys-events`, () =>
    HttpResponse.json({
      data: [
        {
          id: 2,
          ts: "2026-05-19T10:01:00Z",
          op: "projects.UpdateStatus",
          phase: "ok",
          op_id: "uuid-2",
          scope: "issue",
          target_repo: "owner/repo",
          target_number: 42,
          duration_ms: 120,
          level: "INFO",
          error: "",
          attrs: "{}",
        },
        {
          id: 1,
          ts: "2026-05-19T10:00:00Z",
          op: "projects.FetchItems",
          phase: "heartbeat",
          op_id: "uuid-1",
          scope: "daemon",
          target_repo: "",
          duration_ms: 50,
          level: "INFO",
          error: "",
          attrs:
            '{"count":10,"avg_duration_ms":50,"window_start":"2026-05-19T10:00:00Z"}',
        },
      ],
      total: 2,
    })
  ),

  http.get(`${API_BASE}/api/sys-events/summary`, () =>
    HttpResponse.json({
      window: "1h",
      rate_limit: [],
      api_calls: [],
    })
  ),

  http.get(`${API_BASE}/api/detection-events`, () =>
    HttpResponse.json({
      data: [
        {
          id: 1,
          kind: "issue_comment",
          thread_key: "owner/repo#1",
          external_id: "comment-10",
          github_created_at: "2026-05-28T09:00:00Z",
          detected_at: "2026-05-28T09:00:01Z",
          started_at: "2026-05-28T09:00:02Z",
          completed_at: "2026-05-28T09:00:03Z",
          lag_ms: 1000,
          op: "issues.FetchComments",
          attrs: '{"user_login":"alice"}',
          skip_reason: "",
        },
        {
          id: 2,
          kind: "issue_comment",
          thread_key: "owner/repo#2",
          external_id: "comment-20",
          github_created_at: "2026-05-28T09:01:00Z",
          detected_at: "2026-05-28T09:01:01Z",
          started_at: "",
          completed_at: "",
          lag_ms: 1000,
          op: "issues.FetchComments",
          attrs: '{"user_login":"bob"}',
          skip_reason: "no_mention",
        },
      ],
      total: 2,
    })
  ),

  http.get(`${API_BASE}/api/issues`, ({ request }) => {
    const url = new URL(request.url);
    const page = Number(url.searchParams.get("page") ?? 1);
    const limit = Number(url.searchParams.get("limit") ?? 20);
    const offset = (page - 1) * limit;
    const slice = mockIssues.slice(offset, offset + limit);
    return HttpResponse.json({
      data: slice,
      meta: { total: mockIssues.length, page, limit },
    });
  }),

  http.get(`${API_BASE}/api/issues/:owner/:repo/:number`, ({ params }) => {
    const { owner, repo, number } = params;
    const match = mockIssues.find(
      (i) => i.owner === owner && i.repo === repo && String(i.number) === String(number)
    );
    if (!match) {
      return HttpResponse.json(
        { error: { code: "NOT_FOUND", message: "issue not tracked" } },
        { status: 404 }
      );
    }
    return HttpResponse.json({ ...mockIssueDetail, summary: match });
  }),

  http.get(`${API_BASE}/api/issues/:owner/:repo/:number/context`, () =>
    HttpResponse.json(mockContextDocsList)
  ),

  http.get(`${API_BASE}/api/issues/:owner/:repo/:number/context/file`, ({ request }) => {
    const url = new URL(request.url);
    const name = url.searchParams.get("name") ?? "";
    const file = mockContextDocsList.files.find((f) => f.name === name);
    if (!file) {
      return HttpResponse.json(
        { error: { code: "NOT_FOUND", message: "file not found" } },
        { status: 404 }
      );
    }
    return HttpResponse.json({
      name: file.name,
      content: mockContextDocContents[file.name] ?? "",
    });
  }),

  http.get(`${API_BASE}/api/worktrees/gc/candidates`, () =>
    HttpResponse.json({ data: mockGCCandidates, mode: "dry_run" })
  ),

  http.post(`${API_BASE}/api/worktrees/gc/scan`, () =>
    HttpResponse.json({
      ok: true,
      triggered: false,
      message: "GC scanner is not available from the web process; use the daemon",
    })
  ),

  http.get(`${API_BASE}/api/worktrees/gc/history`, () =>
    HttpResponse.json({ data: mockGCHistory, total: mockGCHistory.length })
  ),
];

export const mockDocsTree = {
  nodes: [
    {
      type: "folder" as const,
      name: "runbook",
      path: "runbook",
      children: [
        {
          type: "file" as const,
          name: "persistence-backup.md",
          path: "runbook/persistence-backup.md",
        },
      ],
    },
    {
      type: "file" as const,
      name: "overview.md",
      path: "overview.md",
    },
  ],
};

export const mockDocFileContents: Record<string, string> = {
  "overview.md": "# Overview\n\nThis is the overview document.",
  "runbook/persistence-backup.md":
    "# Persistence Backup\n\nRunbook for backup procedures.",
};

export const mockContextDocsList = {
  dir: "/home/user/.symphony/context/rengotaku/symphony/165",
  exists: true,
  files: [{ name: "_index.md" }, { name: "166.md" }],
};

export const mockContextDocContents: Record<string, string> = {
  "_index.md": "# Parent Issue #165\n\n## Goal\n\nSome goal text here.",
  "166.md": "# Sub Issue #166\n\n## Status\n\nIn progress.",
};
