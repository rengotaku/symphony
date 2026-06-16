# Symphony

**GitHub Projects v2 を起点に、Issue / PR のライフサイクルを Claude エージェントで自動化する常駐デーモン。**

Symphony は GitHub Projects v2 のボードを監視し、`Ready` になった Issue を検知すると、隔離されたサンドボックス内で Claude（[Claude Code](https://claude.com/claude-code)）を起動して実装させ、PR の作成・CI 対応・レビュー応答までを一貫して回します。Issue / PR 上の `@symphony` mention にも応答し、Q&A・仕様議論・PR 修正をボットとして処理します。

> Status: 個人プロジェクト。単一の GitHub アカウント / セルフホスト運用を前提に開発しています。API・設定キーは予告なく変わることがあります。

![Symphony Web UI — Issues ページ](docs/images/web-ui-issues.png)

*`symphony web` の Web UI。issue 単位の run 履歴・Status・生成された PR・トークン消費を一覧でき、詳細を開くと worktree とメンション/レスポンスのタイムラインが見られます。*

---

## 目次

- [何をするのか](#何をするのか)
- [ライフサイクル](#ライフサイクル)
- [アーキテクチャ](#アーキテクチャ)
- [主な機能](#主な機能)
- [前提条件](#前提条件)
- [インストールとビルド](#インストールとビルド)
- [設定](#設定)
- [Multi-Project 運用](#multi-project-運用)
- [使い方](#使い方)
  - [CLI コマンド](#cli-コマンド)
  - [ボット mention](#ボット-mention)
  - [Web UI](#web-ui)
- [開発](#開発)
- [ドキュメント](#ドキュメント)
- [ライセンス](#ライセンス)

---

## 何をするのか

1. **ディスパッチ** — GitHub Projects v2 の Status field を一定間隔でポーリングし、`Ready` のアイテムを拾う。
2. **隔離実行** — Issue ごとに git worktree を切り、[bubblewrap](https://github.com/containers/bubblewrap)（`bwrap`）で隔離したサンドボックス内で `claude` を起動して実装させる。
3. **PR ライフサイクル** — 実装が終わると PR を作成し、CI の結果を監視。失敗時はリトライ、成功時は In review へ遷移させる。
4. **対話応答** — Issue / PR コメントの `@symphony` mention を検知し、Claude の継続セッションで Q&A・仕様議論・PR 修正に応答する。
5. **可観測性** — トークン使用量・run 履歴・プロキシ経由の FQDN アクセスなどを SQLite + jsonl に記録し、Prometheus メトリクスと Web UI で確認できる。

Status の遷移はこうなります:

```
Backlog ──[🚀 リアクション]──▶ Ready → In progress → In review → Done
                                              │
                                              └─[失敗]─▶ Failed ─[@symphony /retry]─▶ Ready
```

## ライフサイクル

| Phase | トリガー | 動作 |
|-------|----------|------|
| **Backlog** | Issue 登録 | `@symphony` で Q&A・仕様議論ができる |
| **Ready** | Issue body に 🚀 リアクション | poller が拾って実装を開始 |
| **In progress** | poller がディスパッチ | worktree + サンドボックスで Claude が実装 → PR 作成 |
| **In review** | PR 作成・CI 成功 | `@symphony` で PR 修正・レビュー応答 |
| **Done** | PR マージ / Issue close | worktree・プールを破棄 |
| **Failed** | 実装フェーズで異常 | エラーコメント投稿。`@symphony /retry` で再走 |

## アーキテクチャ

Symphony は単一バイナリ（`symphony`）の中に複数のサブプロセス / ゴルーチンを束ねた常駐デーモンです。

```
┌──────────────────────────────────────────────────────────┐
│ symphony daemon                                          │
│                                                          │
│  ┌────────────┐   GitHub Projects v2 (GraphQL)           │
│  │  poller    │◀──── Status=Ready をポーリング             │
│  └─────┬──────┘                                          │
│        │ dispatch                                        │
│  ┌─────▼──────┐   git worktree + bwrap サンドボックス      │
│  │  runner    │────▶ claude -p で実装 → PR 作成 → CI 監視  │
│  └────────────┘                                          │
│                                                          │
│  ┌────────────┐   Issue / PR の @symphony mention         │
│  │   bot      │────▶ Claude 継続セッションで応答           │
│  └────────────┘                                          │
│                                                          │
│  ┌────────────┐   long-lived プロセスプール (#pool)        │
│  │   pool     │────▶ mention 応答を高速化                 │
│  └────────────┘                                          │
│                                                          │
│  ┌────────────┐   token mint socket / metrics listener    │
│  │ daemon svc │────▶ 127.0.0.1:7118/metrics 等            │
│  └────────────┘                                          │
└──────────────────────────────────────────────────────────┘

  symphony web  ──▶ React SPA を 127.0.0.1:7117 で配信（ローカル UI）
```

| コンポーネント | 役割 | 詳細ドキュメント |
|----------------|------|------------------|
| **poller** | Projects v2 をポーリングし Ready を検知・並列ディスパッチ | [`docs/symphony.md`](docs/symphony.md) |
| **runner** | worktree + サンドボックスで Claude を起動、watchdog でハング検知 | [`docs/runner.md`](docs/runner.md) |
| **bot** | mention 検知 → Claude 継続セッションで Q&A / Ops 応答 | [`docs/bot.md`](docs/bot.md) |
| **worktree** | Issue ごとの git worktree 管理（per-repo mutex で競合回避） | [`docs/worktree.md`](docs/worktree.md) |
| **pool** | `(issue, phase)` 単位の bwrap+claude プロセスプール | [`observability/README.md`](observability/README.md) |
| **web** | ローカル Web UI（ループバック専用） | [`docs/web.md`](docs/web.md) |
| **persistence** | SQLite 2 ファイル + jsonl イベントログ | [`docs/persistence.md`](docs/persistence.md) |

技術スタック:

- **バックエンド**: Go 1.25 / [Cobra](https://github.com/spf13/cobra)（CLI）/ [Gin](https://github.com/gin-gonic/gin)（HTTP）/ [genqlient](https://github.com/Khan/genqlient)（GraphQL）/ [modernc.org/sqlite](https://gitlab.com/cznic/sqlite)（cgo 不要の SQLite）
- **フロントエンド**: React + TypeScript + Vite / TanStack Query / Tailwind CSS（`symphony` バイナリに embed）
- **隔離**: bubblewrap（`bwrap`）+ tinyproxy（egress 制御）
- **認証**: GitHub App installation token（worktree clone / push）+ Fine-grained PAT（サンドボックス内、任意）

## 主な機能

- **並列実行** — `max_concurrent_runs`（既定 3）まで Ready アイテムを同時処理。worktree は Issue ごとに一意パス（`<repo>--feat-issue-<N>-<hex>`）で衝突しない。
- **プロセスプール** — `(issue_number, phase)` をキーに bwrap+claude を warm しておき、mention 応答を高速化。`qa`（Discussion）と `review`（In review）の 2 phase。
- **ボット mention** — `@symphony` / `@symphony:opus` などのモデル指定、`/retry` `/clear` `/codereset` などの slash command、🚀 リアクションによる実装トリガー。
- **サンドボックス隔離** — bubblewrap で FS を隔離し、tinyproxy で egress を allowlist 制御。サンドボックス内の `GH_TOKEN` は短命の installation token、または専用 PAT。
- **watchdog** — `stream-json` の無音時間を監視し、ハングした claude を kill。tool 実行中・`/compact` 中はグレース期間を延長。
- **CI 連携** — `git push` / PR 作成後はグレース期間を設け、CI 失敗時はリトライ、上限到達で PR を draft 化。
- **レート / トークンガード** — `(thread, mode)` 単位で turn 数・トークン累積に上限。プロンプトインジェクション対策として mention は allowlist 制（fail-secure）。
- **headroom（任意）** — コンテキスト圧縮プロキシを opt-in で挟み、入力トークンを削減（PoC 実測 約55%減）。
- **可観測性** — Prometheus メトリクス（`127.0.0.1:7118/metrics`）、Grafana dashboard（[`observability/dashboards/pool.json`](observability/dashboards/pool.json)）、`symphony stats` / `symphony logs` / `symphony proxy-stats`。

## 前提条件

- **Go 1.25+**
- **Node.js 22+**（フロントエンドビルド時）
- **bubblewrap**（`bwrap`）— サンドボックス実行に必須
- **tinyproxy** — サンドボックスの egress 制御に使用
- **[Claude Code](https://claude.com/claude-code)（`claude` CLI）** — 実装エージェント本体
- **GitHub App** — worktree の clone / push 用 installation token を発行する（必須, #76）
- **GitHub Classic PAT** — Projects v2 GraphQL API のポーリング用（`repo` + `project` + `read:org` + `read:discussion`）

## インストールとビルド

```sh
# 依存解決（Go modules + frontend）
make install

# フロントエンド SPA をビルドして internal/static/dist に embed
make build-frontend

# バイナリをビルド（build-frontend を先に実行すること。
# internal/static/dist を go:embed で取り込むため順序が必要）
make build            # → bin/symphony

# もしくは直接実行
make run ARGS="version"
```

> ビルドと Web UI の起動だけなら **Go と Node だけ**で完結します。bubblewrap / tinyproxy / `claude` / GitHub App / PAT は daemon が実際にエージェントを実行するときに必要になるもので、ビルドや UI 確認には不要です。

動作確認（Web UI を起動して疎通を見る）:

```sh
make install && make build-frontend && make build
./bin/symphony web                 # → http://127.0.0.1:7117
# 別ターミナルで
curl http://127.0.0.1:7117/healthz # → {"status":"ok"}
```

サンドボックス資材（`~/.config/symphony/sandbox`）のインストール（daemon 運用時のみ必要）:

```sh
make install-sandbox
make sandbox-check     # 配置の検証
```

## 設定

設定は **TOML ファイル + 環境変数**の二段構成です。env が常に TOML を上書きします。

- 設定ファイルのテンプレート: [`install/config.toml`](install/config.toml)（全キーの説明をコメントで同梱）
- 環境変数のサンプル: [`install/env.sample`](install/env.sample)

最小限の起動には以下が必要です:

```sh
# Projects v2 ポーリング用 Classic PAT
export GH_CLASSIC_TOKEN=ghp_xxxxxxxxxxxxxxxxxxxx
```

`config.toml` の主なセクション:

| セクション | 役割 |
|------------|------|
| `[poller]` | ポーリング間隔 |
| `[runner]` | claude タイムアウト・watchdog・CI リトライ・コンテキスト整形 |
| `[sandbox]` | bwrap の bind-mount / cache dir / mise 設定 |
| `[github_app]` | **必須**。App ID / installation ID / 秘密鍵 PEM のパス |
| `[bot]` | mention 検知・レート / トークン上限・モデル選択 |
| `[web]` | `symphony web` の bind アドレス（ループバックのみ許可） |
| `[symphony]` | poller の `max_concurrent_runs` |
| `[workspace]` | worktree ルート（既定 `~/Workspace`） |
| `[headroom]` | コンテキスト圧縮プロキシ（opt-in, 既定 false） |

> **秘密鍵の扱い**: GitHub App の private key は環境変数に入れず、必ず PEM ファイルのパス（`chmod 600`）で渡してください。トークン類はコミットしないこと。

## Multi-Project 運用

Symphony の daemon は **1 プロセスで複数の GitHub Projects v2 を並行監視**できます。各 Project は独立したポーラーを持ち、Issue の実行は Project をまたがって並列に走ります。ただし `max_concurrent_runs` / bot レート制限などの **global state は全 Project で共有**されます。

`~/.config/symphony/config.toml` に `[[projects]]` エントリを並べます:

```toml
[[projects]]
project_url     = "https://github.com/orgs/your-org/projects/1"
board_issue_url = "https://github.com/your-org/repo-a/issues/1"
repos           = ["your-org/repo-a"]

[[projects]]
project_url     = "https://github.com/orgs/your-org/projects/2"
board_issue_url = "https://github.com/your-org/repo-b/issues/1"
repos           = ["your-org/repo-b"]

[poller]
interval = "30s"

[symphony]
max_concurrent_runs = 3
```

| フィールド | 必須 | 説明 |
|---|---|---|
| `project_url` | **必須** | GitHub Projects v2 の URL（`https://github.com/orgs/<org>/projects/<N>`） |
| `board_issue_url` | 任意 | Command Board として使う Issue の URL |
| `repos` | 任意 | この Project が対象とするリポジトリ（`owner/repo` 配列）。未設定時は全リポジトリ |

`[poller]` / `[runner]` / `[symphony]` などは **global** セクションで、`[[projects]]` の外に 1 回だけ書きます。

- **Project 数の目安**: PAT 共有（既定間隔）で 〜5 Project、間隔を緩めて 10〜12 Project、GitHub App per-installation で 10〜15 Project 程度（律速はいずれも GitHub API rate limit / ホストリソース）。
- **Global State の共有**: `max_concurrent_runs` と bot レート上限は全 Project 横断で消費されるため、ある Project に Ready が集中すると他 Project の実行が遅延します。偏りが大きい場合は値を上げるか Project を分割してください。
- **後方互換**: 旧形式（トップレベルに `project_url` / `board_issue_url` を直書き）は自動的に `[[projects]]` 1 エントリとして解釈されます。新旧キーの併記は ambiguous config として起動時エラーになります。

起動コマンドの詳細 → [`docs/1.2-startup-commands.md`](docs/1.2-startup-commands.md)

## 使い方

### CLI コマンド

```sh
symphony daemon          # ポーリングデーモンを起動（メイン）
symphony once            # Ready アイテムを 1 件だけ処理（--dry-run で一覧のみ）
symphony web             # ローカル Web UI を起動
symphony clone <repo>    # workspace に repo を clone
symphony tree add|list|rm   # Issue ごとの worktree を管理
symphony status          # In Progress のアイテムを表示
symphony stats           # トークン使用量・run 履歴
symphony logs            # ブランチのログエントリを表示
symphony proxy-stats     # tinyproxy アクセスログから FQDN を集計
symphony version
```

systemd での常駐方法・circuit breaker・`failed` からの復旧は [`docs/deployment/systemd.md`](docs/deployment/systemd.md) を参照。

### ボット mention

Issue / PR コメントの **1 行目**が mention 判定に使われます。

```
@symphony                # デフォルトモデルで Q&A
@symphony:opus           # Opus を指定して Q&A
@symphony /retry         # Failed → Ready に戻して再走
@symphony /clear         # スレッドの Claude セッションをリセット
@symphony /codereset     # host 側 worktree を強制 reset
```

実装の起動は **Issue body に 🚀 リアクション**を付けるのが標準フローです（Backlog → Ready）。

| Reaction | 意味 |
|----------|------|
| 👀 | mention を拾った / 処理中 |
| 😕 | cooldown / 競合のため skip |
| 🚀 | Issue body に付けると Ready へ遷移して実装開始 |

詳細は [`docs/bot-quickstart.md`](docs/bot-quickstart.md) / [`docs/bot-mentions.md`](docs/bot-mentions.md) / [`docs/bot.md`](docs/bot.md) を参照。

### Web UI

```sh
symphony web                          # 既定 127.0.0.1:7117（ループバックのみ）
symphony web --addr 127.0.0.1:18117   # 7117 が使用中なら別ポートを指定
```

GitHub 認証は不要で起動できます。run 履歴・統計をブラウザで確認できます。外部公開はできない設計（bind は loopback のみ許可）です。詳細は [`docs/web.md`](docs/web.md)。

## 開発

```sh
make check        # lint + test
make ci           # CI と同等（lint / vet / build-check / test-cov-ratchet / frontend）
make test         # Go テスト
make test-cov     # カバレッジ計測（ratchet あり）
make test-race    # race detector 付き
make lint         # golangci-lint
make e2e-smoke    # E2E スモークテスト
make genqlient    # GraphQL クライアント再生成
make help         # 全ターゲット一覧
```

カバレッジは ratchet 方式（[`.github/coverage-baseline.txt`](.github/coverage-baseline.txt) を下回ると CI が赤）で管理しています。

## ドキュメント

`docs/` 配下に設計ドキュメントが揃っています（記載規約は [`docs/styleguide.md`](docs/styleguide.md)）。

- **全体像**: [`docs/1.1-web-daemon-roles.md`](docs/1.1-web-daemon-roles.md) 〜 [`docs/1.4-dev-prod-patterns.md`](docs/1.4-dev-prod-patterns.md)
- **サブプロセス構成**: [`docs/2.1-subprocesses-overview.md`](docs/2.1-subprocesses-overview.md) 〜 [`docs/2.5-failure-behavior.md`](docs/2.5-failure-behavior.md)
- **実行フロー**: [`docs/3.1-entry-mechanism.md`](docs/3.1-entry-mechanism.md) 〜 [`docs/3.6-failure-retry.md`](docs/3.6-failure-retry.md)
- **機能別**: [`docs/runner.md`](docs/runner.md) / [`docs/bot.md`](docs/bot.md) / [`docs/worktree.md`](docs/worktree.md) / [`docs/context-docs.md`](docs/context-docs.md) / [`docs/retry.md`](docs/retry.md) / [`docs/persistence.md`](docs/persistence.md)

## ライセンス

[MIT License](LICENSE) で公開しています。
