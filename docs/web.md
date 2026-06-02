# Web UI — `symphony web` subcommand

> 俯瞰: [`docs/1.1-web-daemon-roles.md`](1.1-web-daemon-roles.md)

This document describes the local web UI server added by issue #6. It serves
the React SPA embedded under `internal/static/dist/` and exposes a single
health-check endpoint as a foundation for future API endpoints (metrics in
#3, SSE in #4).

The web subcommand is operationally independent from the symphony coding
daemon and the bot: it runs without GitHub credentials and shares no state
with the poller.

## Quick start

```bash
make build-frontend     # build the React SPA into internal/static/dist
go build ./...          # produce the symphony binary with embedded assets
./symphony web          # listens on http://127.0.0.1:7117/
```

Then open <http://127.0.0.1:7117/> in a browser.

## Subcommand

```
symphony web [--addr ADDR] [--shutdown-timeout DURATION]
```

| Flag                 | Default            | Description                                     |
|----------------------|--------------------|-------------------------------------------------|
| `--addr`             | `127.0.0.1:7117`   | Bind address. Must be a loopback address.       |
| `--shutdown-timeout` | `10s`              | Graceful shutdown grace period.                 |

`SIGINT` / `SIGTERM` triggers graceful shutdown; in-flight requests have up
to `--shutdown-timeout` to drain before the server force-exits.

## Configuration precedence

Three sources, last writer wins:

1. Built-in defaults
2. `[web]` section of `~/.config/symphony/config.toml`
3. `SYMPHONY_WEB_*` env vars
4. `--addr` / `--shutdown-timeout` CLI flags

See `install/config.toml` for the full `[web]` example.

### Env vars

| Env var                          | Default            | Notes                                          |
|----------------------------------|--------------------|------------------------------------------------|
| `SYMPHONY_WEB_ADDR`              | `127.0.0.1:7117`   | Loopback addresses only.                       |
| `SYMPHONY_WEB_SHUTDOWN_TIMEOUT`  | `10s`              | Graceful shutdown grace.                       |
| `SYMPHONY_WEB_READ_TIMEOUT`      | `10s`              | `http.Server.ReadTimeout`.                     |
| `SYMPHONY_WEB_WRITE_TIMEOUT`     | `10s`              | `http.Server.WriteTimeout`.                    |
| `SYMPHONY_WEB_IDLE_TIMEOUT`      | `60s`              | `http.Server.IdleTimeout`.                     |

## Endpoints

| Path                       | Method | Response                                                            |
|----------------------------|--------|---------------------------------------------------------------------|
| `/healthz`                 | GET    | `200 OK` with body `{"status":"ok"}`. Liveness check, no auth.      |
| `/api/metrics`             | GET    | Paged list of `metrics` rows (see below).                           |
| `/api/metrics/{item_id}`   | GET    | One row + latest log file path. `404` when not found.               |
| `/api/metrics/aggregate`   | GET    | SUM aggregates grouped by `day` / `model` / `repo`.                 |
| `/api/runs/history`        | GET    | List of past run log files under `~/.config/symphony/logs/**`. Filters: `kind`, `repo`, `q`, `from`, `to`, `limit`, `offset`. |
| `/api/runs/history/{id}/log`    | GET | `text/plain` body of `<id>.log`. Supports `Range: bytes=-N` for tail-N. |
| `/api/runs/history/{id}/events` | GET | `text/plain` body of `<id>-events.jsonl` with secrets masked.        |
| `/api/worktrees`           | GET    | List worktrees under `<workspace.dir>`. Optional `?repo=` filter.   |
| `/api/worktrees`           | POST   | Add an issue worktree. Body: `{"issue_url": "https://github.com/owner/repo/issues/N"}`. `201 Created` on success. |
| `/api/worktrees/clone`     | POST   | Clone a repo's `main` worktree. Body: `{"repo": "owner/repo"}` or `{"repo": "https://github.com/owner/repo"}`. `201 Created` on fresh clone, `200 OK` when main already existed, `409 Conflict` when a clone for the same repo is in flight. |
| `/api/worktrees`           | DELETE | Remove a worktree. Body: `{"path": "<abs path under workspace.dir>"}` (or `?path=`). Paths outside `<workspace.dir>` are rejected (`400`). `204 No Content` on success. |
| `/*` (any)                 | GET    | Embedded SPA. Unknown paths fall back to `index.html` for client-side routing on hard refresh. |

SSE live log endpoints attach to the same gin engine in #8.

### Metrics API conventions

All `/api/metrics*` endpoints read `~/.config/symphony/metrics.db` in
read-only mode (`?mode=ro&_pragma=query_only(1)`). The daemon's writer
connection is not affected. When the DB file does not exist yet (fresh
install), list / aggregate return `200` with an empty array; detail returns
`404`.

Envelope (success):

```json
{"data": <row | row[] | agg[]>, "meta": {...}}
```

Envelope (error):

```json
{"error": {"code": "INVALID_PARAM" | "NOT_FOUND" | "QUERY_FAILED", "message": "..."}}
```

#### `GET /api/metrics`

| Param        | Type     | Notes                                                       |
|--------------|----------|-------------------------------------------------------------|
| `repo`       | string   | Exact match (`owner/name`).                                 |
| `issue_kind` | string   | Exact match (`feat` / `fix` / `docs` / ...).                |
| `model`      | string   | Exact match (`claude-sonnet-4-6` / ...).                    |
| `from`       | RFC3339  | Inclusive lower bound on `started_at`.                      |
| `to`         | RFC3339  | Exclusive upper bound on `started_at`.                      |
| `limit`      | int      | Default `50`, max `500`. Values above max are clamped.      |
| `offset`     | int      | Default `0`.                                                |

`meta = {total, limit, offset}`. Rows are ordered by `started_at` DESC.

#### `GET /api/metrics/{item_id}`

Returns the most recent `metrics` row for the given item_id plus a
`log_file` field (string or `null`) pointing to the latest
`~/.config/symphony/logs/<item_id>-*.log`. Proxy and debug log files are
excluded; the newest by mtime wins.

#### `GET /api/metrics/aggregate`

| Param        | Type     | Notes                                                       |
|--------------|----------|-------------------------------------------------------------|
| `groupBy`    | enum     | Required. One of `day`, `model`, `repo`.                    |
| `repo`, `issue_kind`, `model`, `from`, `to` | — | Same semantics as list.        |

Each row: `{key, runs, input_tokens, output_tokens, cache_read, cache_write}`.
All token fields are SUM across the group. Ordered by `key` ASC.

`meta = {groupBy, from, to}`.

### Run ID format and attempt suffix (#121)

Flow run log files use the stem `<itemID>-<unix>` as their run-ID. When a run
is a retry (attempt ≥ 2) the runner appends `_attempt-N` to the itemID part:

```
attempt 1:  <itemID>-<unix>           (no suffix — backward compatible)
attempt 2:  <itemID>_attempt-2-<unix>
attempt 3:  <itemID>_attempt-3-<unix>
```

The `MakeRunID(itemID, attempt)` helper (internal/web/runs.go) generates the
base stem. `parseRunID(runID)` performs the reverse two-stage extraction:
first strips the trailing `-<unix>` timestamp, then strips `_attempt-N`.

### History API (#86)

`/api/runs/history*` does not touch `metrics.db`. It enumerates files
directly under `~/.config/symphony/logs/` (flow runs) and
`~/.config/symphony/logs/bot/` (bot Q&A runs). Sidecar files
(`-proxy.log`, `-events.jsonl`, `-debug.txt`) are filtered out.

#### `GET /api/runs/history`

| Param      | Type    | Notes                                                                          |
|------------|---------|--------------------------------------------------------------------------------|
| `kind`     | enum    | `flow` / `bot` / `all` (default `all`).                                        |
| `repo`     | string  | Substring match on the derived `source` (`owner/name#num`) for bot runs.       |
| `q`        | string  | Substring match on `id` or `source`.                                           |
| `from`     | RFC3339 | Inclusive lower bound on the run's start time (parsed from the filename).      |
| `to`       | RFC3339 | Exclusive upper bound.                                                         |
| `limit`    | int     | Default `200`.                                                                 |
| `offset`   | int     | Default `0`.                                                                   |
| `group_by` | string  | `item` — re-sorts filtered results by `(itemID ASC, startedAt DESC)` to cluster retries. Default (absent): `startedAt DESC` globally. |

Each row: `{id, item_id, kind, source, attempt, started_at, ended_at, log_size_bytes, has_events}`.

- `item_id` — the decoded itemID without the `_attempt-N` suffix (additive field, #121).
- `attempt` — 1-based attempt number; 1 for the first run, 2+ for retries (additive field, #121).
- `started_at` is derived from the `<...>-<unix>` suffix in the filename;
  `ended_at` is the file's mtime.
- Default sort: `started_at` DESC (newest first globally).
- With `?group_by=item`: `(item_id ASC, started_at DESC)` — same-itemID rows are clustered with newest attempt first.

The `attempt` and `item_id` fields are additive — existing clients that do not
read them continue to work unchanged.

**History UI display:**

The history list page shows an `Attempt` column. Rows with `attempt ≥ 2` show a
violet badge displaying the attempt number. Rows with the same `item_id` are
visually grouped by alternating background shading.

**`source` field semantics:**
- **bot runs** — `owner/repo#num` (derived from the filename stem, unchanged).
- **flow runs** — worktree basename looked up from `metrics.db` via a single
  `SELECT item_id, worktree_path FROM metrics WHERE item_id IN (...)` bulk
  query (e.g. `symphony--feat-issue-9-abc123`). Lookup is best-effort:
  when `metrics.db` does not exist, is unreachable, or has no matching row
  for the run, the raw item-id stem (e.g. `PVTI_aaa`) is returned instead.

#### `GET /api/runs/history/{id}/log`

Returns `text/plain` body of the matching `.log` file. The `id` is
validated against `^[A-Za-z0-9_.-]+$` and resolved with
`filepath.Clean` to prevent path traversal. Supports `Range:
bytes=-N` (suffix form) so the SPA can tail huge logs.

#### `GET /api/runs/history/{id}/events`

Returns `text/plain` body of `<id>-events.jsonl`. Secrets are masked
server-side before the body leaves the process: GitHub tokens
(`ghs_…`, `ghp_…`, `github_pat_…`) and `Bearer …` Authorization values
are replaced with `***REDACTED***`. Returns `404` when the file is
missing — past runs without hook output simply have no sidecar.

## Frontend pages

The embedded SPA exposes the following routes:

| Path                  | h1 / nav label   | Description                                                                                |
|-----------------------|------------------|--------------------------------------------------------------------------------------------|
| `/`                   | **History runs** / Runs | Flow run metrics list. Backed by `GET /api/metrics` (metrics DB). Shows Repo, Worktree, live highlight, and Live → badge for active runs. bot runs do not appear here — see `/runs/history`. |
| `/runs/:itemId`       | —                | Run detail. Backed by `GET /api/metrics/{item_id}`.                                        |
| `/runs/live`          | Live             | Active run list (#11). Backed by `GET /api/runs`. Polls every 5s.                          |
| `/runs/live/:runId`   | —                | Live log viewer (#11). One SSE connection on `/api/runs/{run_id}/log` + `/heartbeat` poll. |
| `/runs/history`       | **Logs** / Logs  | All past run log files (flow + bot). Backed by `GET /api/runs/history`. Polls every 30s. Use this view to see bot runs or when the metrics DB has no entry for a run. |
| `/runs/history/:id`   | —                | Past run log viewer (#86). One-shot `GET /api/runs/history/:id/log` and `…/events`. No SSE. Two tabs: **Log** (raw stderr, always raw) and **Events** (structured hook events timeline). |
| `/charts`             | Charts           | Token usage charts (#10). Backed by `GET /api/metrics/aggregate`. Independent filters.     |
| `/worktrees`          | Worktrees        | List, clone, add, and remove worktrees (#100). Backed by `/api/worktrees*`. Clone / add forms support cancel via `AbortController`. |

### Role distinction: `/` (History runs) vs `/runs/history` (Logs)

| Dimension         | `/` — History runs                           | `/runs/history` — Logs                        |
|-------------------|----------------------------------------------|-----------------------------------------------|
| Data source       | `metrics.db` (SQLite)                        | Log files under `~/.config/symphony/logs/`    |
| Run kinds         | **flow only** (metrics are written by the coding daemon) | **flow + bot** (all log files)     |
| Extra columns     | Repo, Worktree, Live highlight / Live → badge | Kind badge, file size                         |
| Link label        | —                                            | "View logs" (previously "Open →")             |

### `/runs/history/:id` — Log tab vs Events tab (#113)

The detail page has two tabs that show different data sources:

| Tab    | Source file           | Display mode       | Content                                                   |
|--------|-----------------------|--------------------|-----------------------------------------------------------|
| Log    | `<id>.log`            | **Raw only** (no toggle) | Plain stderr from the claude process — e.g. `[bot] ...` lines and Claude SDK errors. Never parsed through EventTimeline to avoid misclassification. |
| Events | `<id>-events.jsonl`   | Parsed (toggle to raw) | Structured hook events written by Claude Code hooks. Each line is a JSON object with `hook`, `ts`, and `data` fields. Displayed as an `EventTimeline` with `hook` kind badge (violet). |

Known hook names and their summaries:

| `hook` value        | Summary format                                   |
|---------------------|--------------------------------------------------|
| `InstructionsLoaded`| `instructions: <basename> [<memory_type>]`       |
| `PreToolUse`        | `pre_tool: <tool_name>`                          |
| `PostToolUse`       | `post_tool: <tool_name>`                         |
| `Stop`              | `stop: reason=<stop_reason>`                     |
| Any other           | `hook: <hook_event_name>`                        |

The `hook` `LogEventKind` is rendered with a violet badge in `EventTimeline`. Unknown `type`-based events still pass through as-is (forward-compatible; see `kindFromRecord` in `frontend/src/schemas/runs.ts`). The on-disk JSONL schema is never modified — only the read/render side is hook-aware.

### `/runs/live` & `/runs/live/:runId` behavior (#11)

- **What shows up**: the list mixes both the coding daemon's flow runs
  and the `@symphony` bot Q&A runs (#74). Each row carries a `kind`
  badge — `flow` (coding) vs `bot` (Q&A) — so a single screen answers
  "is claude doing anything right now?" without a tab switch. The
  sidecar `<run_id>.run.json` written by `internal/proxy.Manager` is
  what lets `scanActiveRuns` find bot logs even though they live under
  `~/.config/symphony/logs/bot/<run_id>.log` rather than `logs/`. A run
  with no sidecar (pre-#74 daemons) is treated as `flow` for backward
  compatibility.
- **Active list polling**: `/api/runs` is polled every 5 s via React Query
  `refetchInterval`. Per #11 DoD the list page never opens an SSE
  connection — that is reserved for the detail page.
- **Single SSE per detail page**: `/runs/live/:runId` opens exactly one
  `EventSource` against `/api/runs/{run_id}/log`. The hook closes it on
  unmount or `runId` change, which also stops the server-side
  `FollowLines` goroutine via `c.Request.Context()` cancellation.
- **Backfill**: initial connect requests `?since=50` to backfill the last
  50 lines. Reconnects request `?since=0` so we don't replay already-seen
  lines.
- **Event buffer**: client keeps the most recent **1000 events** (FIFO trim).
  Override per session with `?max_events=<N>` query param (clamped to
  100–5000; values outside that range fall back to 1000). Events are
  rendered with virtual scroll (only visible rows are in the DOM) when
  the count is ≥ 20; below 20 the list renders normally.
- **Phase Timeline**: displayed below the Heartbeat panel. Heartbeat events'
  `phase` field is accumulated client-side into a list of `PhaseSegment`
  entries (no backend change required). Each segment tracks the start time,
  end time, and duration. The panel shows a horizontal stacked bar (each
  segment's width proportional to its duration and color-coded by phase)
  plus a text list `idle 12s → thinking 45s → writing 3m12s`. The last
  segment shows `(進行中)` while the run is still active.
- **Reconnect strategy**: exponential backoff `1s → 2s → 4s → 8s → 16s`
  (capped at 16 s) for up to 5 attempts. After exhaustion, the badge
  shows `切断` and a `再接続` button is offered.
- **Heartbeat panel**: `/api/runs/{run_id}/heartbeat` is polled every 5 s
  to surface `phase`, `tools`, `api`, and `last_tool` separately from
  the streaming event log.

### `/charts` controls

- **Group by**: `day` / `model` / `repo`. Switches the X-axis. Persisted to `?groupBy=`.
- **Period**: `7d` / `30d` / `90d` / `custom`. Defaults to `7d`. `custom` reveals date pickers; presets compute `from`/`to` client-side. Persisted to `?preset=`, `?from=`, `?to=`.
- **Chart type**: `Bar` (stacked) / `Line`. Only active for `groupBy=day` (category groupings always use bar). Persisted to `?type=`.

Aggregations on `model` / `repo` are sorted by `input + output + cache` total descending and capped at the top 10 entries; the remainder collapses into a single `Other (N)` bar. `cache` is the sum of `cache_read + cache_write` returned by the API (client-side addition only — no re-aggregation).

### `/worktrees` controls (#100)

The page mirrors the `symphony clone` / `symphony tree` CLI flows in a UI form. All three actions return synchronously (no jobs, no SSE) per #100 decision (a):

- **Clone repository**: text input + `Clone` button. Accepts `owner/repo` or `https://github.com/owner/repo[.git]`. While the request is in flight, a `Cancel` button is exposed — pressing it triggers `AbortController.abort()`, which cancels the request context server-side and kills the running `git clone` via `exec.CommandContext`. The backend's `worktree.ensureMainLocked` removes the half-populated main directory on cancellation so the slot is clean for the next attempt (#100 decisions e / e-1 / e-2).
- **Add issue worktree**: text input + `Add` button. Same `Cancel` semantics as above. On any failure (including cancellation mid-`git worktree add`), the server runs a best-effort `git worktree prune` so a stale entry does not block the next attempt.
- **Remove**: each row has a `Remove` button (disabled for the repo's `main` branch). Clicking opens a confirmation modal showing the branch and full path. The DELETE request sends `{"path": <abs path>}`; paths outside `<workspace.dir>` are rejected server-side with `400`.

Credentials are never sent over HTTP — the server mints installation tokens from the daemon's local socket on each request, mirroring `symphony clone` (#100 "やってはいけないこと" 1). When the daemon is not running, the handler degrades to ambient git auth; public-repo clones still succeed.

### API base URL resolution (#71)

フロントエンドの API 呼び出しは **常に絶対パス `/api/...` に解決される** こと。
`apiClient` (ky) の `prefixUrl` を `window.location.origin + "/"` にすることで、
SPA のネストルート (`/runs/<itemId>` 等) で `apiClient.get("api/metrics/...")`
を呼んでも、ブラウザが「現在ページ URL からの相対」として
`/runs/api/metrics/<itemId>` のような誤 URL を解決してしまう事故を防ぐ。

実装は `frontend/src/api/baseUrl.ts` の `resolveApiBaseUrl()` に集約しており、
`VITE_API_BASE_URL` が **未定義** または **空文字** のときは
`window.location.origin + "/"` にフォールバックする。
明示的な値が set されているとき (例: `vite dev` 経由で
`http://localhost:8080` を叩く dev 経路) はそちらを優先する。

`VITE_API_BASE_URL` を **空文字で set しない** こと (未定義のままにする)。
`/` 始まりや空文字を ky の `prefixUrl` に渡すと「root 相対」と
「絶対 URL」で微妙に挙動が違うため、絶対 URL に揃えるのが prod / dev 両方で
最も予測可能。

## Localhost-only enforcement

The server refuses to start when bound to anything other than a loopback
address:

| `--addr`            | Result                                                        |
|---------------------|---------------------------------------------------------------|
| `127.0.0.1:7117`    | OK                                                            |
| `localhost:7117`    | OK                                                            |
| `[::1]:7117`        | OK                                                            |
| `0.0.0.0:7117`      | **Rejected** — all-interfaces bind is forbidden.              |
| `:7117`             | **Rejected** — empty host == all interfaces.                  |
| `192.168.1.1:7117`  | **Rejected** — external IPs are forbidden.                    |
| `not-an-addr`       | **Rejected** — malformed.                                     |

Exposing the UI to non-loopback addresses requires a separate authentication
story (out of scope for #6, parent #1 Q3 decision). Until that lands, the
binary will not bind anywhere reachable from the network.

## Architecture

The server is built on `github.com/gin-gonic/gin`, mirroring the
`rengotaku/my-boilerplate` `go-react-spa` template:

```
cmd/web.go                          cobra subcommand (thin wrapper)
internal/web/server.go              server lifecycle (timeouts, graceful shutdown, addr validation, RO db open)
internal/web/handler.go             Routes(staticHandler, *MetricsAPI) — gin engine
internal/web/metrics_handler.go     /api/metrics list / detail / aggregate
internal/metrics/store_readonly.go  OpenReadOnly + list / count / get / aggregate (SUM)
internal/static/                    //go:embed of frontend/dist build output (PR #13)
```

`internal/web.Run(ctx, cfg)` owns the lifecycle. Cobra's `RunE` calls it
after parsing flags and loading config. Shutdown is driven by ctx
cancellation, which the cobra wrapper hooks to `SIGINT` / `SIGTERM`.

## Default port (#43)

`127.0.0.1:7117` is a temporary placeholder per #6 Decision Log D1. Once
the multi-repo / multi-issue port allocation strategy in #43 lands, the
default will switch to a deterministic per-issue allocation. The `--addr`
flag and `SYMPHONY_WEB_ADDR` env var remain the operator's escape hatch.

## Related issues

- Parent #1 — Web UI overview and decision log.
- #7 — Metrics HTTP API (this document, third section onward).
- #8 — Live run SSE stream (attaches to the same gin engine).
- #5 / PR #13 — Frontend scaffold and `internal/static` embed glue.
- #43 — Port allocation strategy across repos and issues.
