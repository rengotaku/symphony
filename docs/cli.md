# Symphony CLI — clone & tree

`symphony clone` and `symphony tree …` expose the worktree subsystem
(`internal/worktree`, #98) as user-facing commands so an operator can
prepare repositories and per-issue worktrees without going through the
bot or the runner (#99 Phase 2).

## Scope

The CLI surface is intentionally minimal:

| Command | Purpose |
|---------|---------|
| `symphony clone <owner/repo>` | Clone the canonical main worktree into `<workspace.dir>/<repo>/main`. |
| `symphony tree add --issue <URL>` | Create a per-issue worktree under `<workspace.dir>/<repo>/<repo>--feat-issue-<N>-<hex>`. |
| `symphony tree list [--repo <name>]` | List worktrees under a repo's main. |
| `symphony tree rm <path>` | Remove a worktree (path must sit under `<workspace.dir>`). |

## Workspace layout

```
<workspace.dir>/
└── <repo>/
    ├── main/                                  ← created by `symphony clone`
    └── <repo>--feat-issue-<N>-<hex>/          ← created by `symphony tree add`
```

`<workspace.dir>` resolves in order:

1. `SYMPHONY_WORKSPACE_DIR` env var.
2. `[workspace] dir` in `~/.config/symphony/config.toml`.
3. `<home>/Workspace`.

## Token resolution

All three token-bearing operations (`clone`, `tree add`) resolve the
GitHub App installation token in this order:

1. `--token <ghs_...>` flag (CI / scripted callers).
2. `SYMPHONY_GH_TOKEN` env var.
3. Daemon Unix socket at `~/.config/symphony/daemon.sock`
   (override with `SYMPHONY_SOCKET_PATH`). When `symphony daemon` is
   running it mints a token with at least 10 minutes of remaining TTL.
4. _Empty_ — falls back to ambient git credentials (SSH origin,
   `~/.netrc`). No error.

The token is **never** placed on the git command line. The worktree
subsystem injects it via a 0600 tmp gitconfig file containing
`http.https://github.com/.extraheader = AUTHORIZATION: basic …`, then
removes the file immediately after the git command finishes (see
`internal/worktree/credential.go`).

## Examples

```bash
# Clone — first time on a host. Uses daemon socket if `symphony daemon`
# is running; otherwise pass --token explicitly.
symphony clone rengotaku/symphony

# Equivalent with a full URL:
symphony clone https://github.com/rengotaku/symphony

# Create a per-issue worktree. stdout format:
#   path=/home/me/Workspace/symphony/symphony--feat-issue-99-abc12345
#   branch=feat/issue-99-abc12345
symphony tree add --issue https://github.com/rengotaku/symphony/issues/99

# List worktrees of the repo whose worktree you're sitting in:
symphony tree list

# Or pick a repo explicitly:
symphony tree list --repo symphony

# Remove a worktree. Prompts for confirmation:
symphony tree rm /home/me/Workspace/symphony/symphony--feat-issue-99-abc12345

# CI-friendly: skip the prompt.
symphony tree rm -f /home/me/Workspace/symphony/symphony--feat-issue-99-abc12345
```

## `symphony tree add` output format

`tree add` prints two lines on success:

```
path=<absolute worktree path>
branch=<branch name>
```

This is **symphony native** — it is not compatible with `wt tree add`'s
historical `CD:<path>` / `BRANCH:<branch>` format. Scripts that drove the
old wt binary need to be updated; `awk -F= '$1=="path"{print $2}'` is a
reasonable one-liner.

## Daemon socket

The token-mint socket is started automatically by `symphony daemon` and
exposes a single endpoint:

```
GET /token   → 200 {"token":"ghs_..."}
```

The socket file is chmod 0600 so other UIDs on the host cannot fetch
tokens by dialing it. Sample manual usage:

```bash
curl --unix-socket ~/.config/symphony/daemon.sock http://unix/token
```

If `symphony daemon` is not running, `symphony clone` and `symphony tree
add` fall back to `SYMPHONY_GH_TOKEN` / `--token` / ambient git auth —
the socket is an optional convenience, not a hard dependency.

The same socket is consumed by the web UI's `/api/worktrees*` handlers
(#100) so the Worktrees page can clone, add, and remove worktrees with
the same credential story as the CLI. Tokens are not accepted over
HTTP — see `docs/web.md` for the API shape.
