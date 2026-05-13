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
  },
];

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

export const handlers = [
  http.get(`${API_BASE}/api/metrics`, ({ request }) => {
    const url = new URL(request.url);
    const { filtered, limit, offset, total } = applyFilters(mockMetrics, url);
    return HttpResponse.json({
      data: filtered,
      meta: { total, limit, offset },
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
];
