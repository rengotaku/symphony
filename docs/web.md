# Web UI — `symphony web` subcommand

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

| Path        | Method | Response                                                            |
|-------------|--------|---------------------------------------------------------------------|
| `/healthz`  | GET    | `200 OK` with body `{"status":"ok"}`. Liveness check, no auth.      |
| `/*` (any)  | GET    | Embedded SPA. Unknown paths fall back to `index.html` for client-side routing on hard refresh. |

Additional API endpoints (metrics, SSE) attach to the same gin engine in
later issues (#3, #4).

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
cmd/web.go               cobra subcommand (thin wrapper)
internal/web/server.go   server lifecycle (timeouts, graceful shutdown, addr validation)
internal/web/handler.go  Routes(staticHandler) — gin engine with /healthz + SPA fallback
internal/static/         //go:embed of frontend/dist build output (PR #13)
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
- #3 — Metrics HTTP API (consumes this server's gin engine).
- #4 — Live run SSE stream (consumes this server's gin engine).
- #5 / PR #13 — Frontend scaffold and `internal/static` embed glue.
- #43 — Port allocation strategy across repos and issues.
