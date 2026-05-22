# Symphony Pool Observability

Prometheus metrics + Grafana dashboard for the long-running mention pool
(parent issue [#216](https://github.com/rengotaku/symphony/issues/216), this
slice [#223](https://github.com/rengotaku/symphony/issues/223)).

## `/metrics` endpoint

The `symphony daemon` process hosts a dedicated Prometheus scrape
endpoint on `127.0.0.1:7118/metrics` (configurable via
`SYMPHONY_METRICS_ADDR` or the `[metrics] addr` key in
`~/.config/symphony/config.toml`). It is **not** the same listener as the
`symphony web` UI on `:7117` — pool metrics are registered in the
daemon's in-process `prometheus.DefaultRegisterer`, and the web process
runs separately with an empty registry. The daemon owns the scrape
surface so a scrape sees live counters.

The listener is loopback-only (`127.0.0.1`, `localhost`, or `::1`).
Non-loopback binds are rejected at daemon startup to mirror #6's
localhost-only posture for the web UI. Empty `SYMPHONY_METRICS_ADDR`
disables the listener entirely (the recorder still ticks counters in
memory; only the scrape surface is missing).

Quick smoke check:

```sh
curl -s http://127.0.0.1:7118/metrics | grep '^symphony_pool_'
```

You should see series for `symphony_pool_hit_total`,
`symphony_pool_miss_total`, `symphony_pool_warmed_total`,
`symphony_pool_destroyed_total`, `symphony_pool_restart_total`,
`symphony_pool_circuit_breaker_total`,
`symphony_pool_mention_latency_seconds_*`,
`symphony_pool_turn_duration_seconds_*`, `symphony_pool_active`, and
`symphony_pool_token_usage_total`. Before any mention has fired the
counters are 0 but the series are still registered.

## Metric catalogue

All counters/histograms carry the `phase` label (`qa` | `review`) per the
#216 Decision Log #1 pool-key shape; `qa` and `review` have different
mention rates and lifetimes, and rolling them up loses signal.

| Metric | Type | Labels | Notes |
| --- | --- | --- | --- |
| `symphony_pool_hit_total` | counter | `repo`, `phase` | Mention served from the warm pool worker. |
| `symphony_pool_miss_total` | counter | `repo`, `phase`, `reason` | `reason ∈ {cold_start, fallback, circuit_breaker}`. |
| `symphony_pool_warmed_total` | counter | `repo`, `phase` | Fresh pool successfully spawned. |
| `symphony_pool_destroyed_total` | counter | `repo`, `phase`, `reason` | Every destroy (idle, LRU, restart, manager-close, …). |
| `symphony_pool_restart_total` | counter | `repo`, `phase`, `reason` | Subset of destroys that are *operational* restarts: `mode_switch`, `health_check_failure`, `token_threshold`. Idle/LRU/issue-close are deliberately excluded (pure reclamation, no planned replacement — see #250). |
| `symphony_pool_circuit_breaker_total` | counter | `repo`, `phase` | `CLOSED→OPEN` / `HALF_OPEN→OPEN` transitions only — not per-rejection. |
| `symphony_pool_mention_latency_seconds` | histogram | `repo`, `phase`, `mode` | Dispatcher entry → first assistant text. Buckets: `ExponentialBuckets(0.1, 2, 12)` (0.1s..~400s). |
| `symphony_pool_turn_duration_seconds` | histogram | `repo`, `phase`, `mode` | Pool/fallback wall-clock for the response (always ≤ mention latency). |
| `symphony_pool_active` | gauge | `phase` | Live pool processes. Driven by warm/destroy as a balanced pair. |
| `symphony_pool_token_usage_total` | counter | `repo`, `phase`, `kind` | `kind ∈ {input, output, cache_creation, cache_read}`. Zero-token observations are dropped (see `OnTokenUsage` in `internal/observability/prometheus.go`). |

### Label cardinality discipline

Per #223 "やってはいけないこと":

- ❌ **Never** add `mention_id` or `issue_number` as Prometheus labels —
  they explode cardinality and break the registry.
- ✅ `repo` is `<owner>/<repo>` collapsed into a single label value
  (one entry per active GitHub repo — naturally bounded).
- ✅ `phase` is the small enum `{qa, review}`.
- `pool_id` in the form `<owner>/<repo>#<issue>:<phase>` appears in
  **structured logs only** (see `dispatch.go`), never as a metric label.

## Prometheus scrape config

Minimal `prometheus.yml` snippet for a local daemon:

```yaml
scrape_configs:
  - job_name: symphony
    static_configs:
      - targets: ['127.0.0.1:7118']  # SYMPHONY_METRICS_ADDR
```

Override `SYMPHONY_METRICS_ADDR` if you've moved the listener (for
example `127.0.0.1:9100` to align with a node_exporter convention) and
update both `prometheus.yml` and the Grafana datasource. The `/metrics`
path is the Prometheus exposition default and is not configurable.

## Grafana dashboard import

The dashboard JSON lives at `observability/dashboards/pool.json` and is
treated as source-of-truth (dashboards-as-code per #223 "やってはいけない
こと" #2 — do not maintain a divergent copy in the Grafana UI).

### Pre-requisites

1. A Prometheus datasource configured in Grafana, scraping the Symphony
   daemon (see snippet above).
2. The dashboard targets `${DS_PROMETHEUS}` as a template variable so the
   same JSON works against any Prometheus datasource name — pick yours
   on import.

### Import steps

1. Grafana → **Dashboards** → **New** → **Import**.
2. Click **Upload dashboard JSON file** and choose
   `observability/dashboards/pool.json`. (Or paste the contents into the
   "Import via panel json" box.)
3. On the import form:
   - **Name**: leave as `Symphony Pool Observability` (the `uid` is
     `symphony-pool` — keep it so URLs are stable across re-imports).
   - **Folder**: pick whichever folder you keep ops dashboards in.
   - **DS_PROMETHEUS**: select the Prometheus datasource from step 1.
4. Click **Import**.

### Panels

The dashboard ships with eight panels:

1. **Pool Hit Rate (qa vs review)** — `hit / (hit + miss)` by phase.
   The headline KPI.
2. **Cold Start Rate (qa vs review)** — fraction of dispatches that paid
   the cold-start cost (`reason=cold_start` only — `fallback` and
   `circuit_breaker` are operational signals, not warmth signals).
3. **Mention Latency p50/p95/p99 — qa**.
4. **Mention Latency p50/p95/p99 — review** (separate panel because the
   review-phase latency profile is dominated by long Edit/Bash loops).
5. **Active Pools (by phase)** — gauge per `phase`; a monotonically
   rising line points at a leak.
6. **Restarts by Reason** — `symphony_pool_restart_total` split by
   reason; `mode_switch` should be 0 in steady state when
   `SYMPHONY_POOL_RESTART_ON_MODE_SWITCH=false`.
7. **Token Usage (per second, by kind)** — `cache_read` should dominate
   on the warm path; a flat `cache_read` line during sustained traffic
   means the cache TTL expired.
8. **Circuit Breaker Trips** — `OPEN` transitions per phase.

The `$phase` template variable at the top of the dashboard lets you
filter every panel except the per-phase latency panels (which are
intentionally fixed to qa and review respectively).

### Empty-state behaviour

Per DoD #4 in #223, every panel renders cleanly with no data — the rate
queries collapse to `NaN`, which Grafana plots as an empty series rather
than an error. Importing on a fresh deployment and seeing blank graphs is
the expected state until the first mention fires.

## Updating the dashboard

Edit panels in Grafana, then **Share → Export → Save to file** and commit
the JSON back to `observability/dashboards/pool.json`. Do **not** edit
the JSON by hand for anything beyond renames or PromQL tweaks — Grafana's
schema fields drift between versions.
