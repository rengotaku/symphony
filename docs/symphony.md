> **俯瞰**: daemon 全体のサブプロセス構成は [`docs/2.1-subprocesses-overview.md`](2.1-subprocesses-overview.md) を参照してください。

# Symphony Poller — Parallel Execution

This document covers the symphony main-pipeline poller (`internal/symphony/poller.go`)
that drives the **Ready → In progress → In review** flow.

## Parallel execution (`max_concurrent_runs`)

By default the poller picks up up to **3 Ready items simultaneously** and runs
each one as an independent goroutine. Previously (Decision Log 20) the limit was
hardcoded to 1; it is now configurable via `[symphony] max_concurrent_runs`.

### Configuration

| Key | Env var | Default | Effect |
|-----|---------|---------|--------|
| `[symphony] max_concurrent_runs` | `SYMPHONY_MAX_CONCURRENT_RUNS` | `3` | Maximum simultaneously in-progress items |

Set to `1` to restore the legacy single-run behaviour.

### Safety guarantees

| Concern | How it's handled |
|---------|-----------------|
| **Worktree path collision** | Each worktree is placed at `<repo>--feat-issue-<N>-<randomHash>` — per-issue uniqueness regardless of concurrency |
| **Same issue dispatched twice** | `State.TryAcquire(item.ID)` is an atomic check-and-set; a second pickup of the same item within the same or any concurrent poll cycle returns `false` and is skipped |
| **Rate-limit suppression** | `ShouldSkipDispatch` is evaluated once at the top of `poll()`, before the dispatch loop; in-flight goroutines are unaffected and continue to completion |
| **Shutdown drain** | `poller.wg.Wait()` in `Run()` ensures all goroutines finish (and call `state.Release`) before the poller exits |
| **Repo-level mutex** | `internal/worktree/repolock.go`'s `repoLockMap` provides an in-process per-`owner/repo` mutex so concurrent items from the same repo serialize their worktree operations |

### Choosing a value

- **Default (3)**: safe for most deployments; three parallel Claude processes
  provide ~3× throughput without overloading GitHub API rate limits or the host.
- **Higher values**: raise if your GitHub API rate limit and host resources
  allow; the poller itself imposes no hard cap.
- **1**: legacy mode — one item at a time, equivalent to pre-#424 behaviour.
- **0 or negative**: treated as "not set"; falls back to the default of 3.

### Example config

```toml
[symphony]
max_concurrent_runs = 3
```

Or via env:

```sh
export SYMPHONY_MAX_CONCURRENT_RUNS=5
```
