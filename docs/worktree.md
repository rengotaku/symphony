# Worktree Management

> 第3章 フロー俯瞰: [`docs/3.4-end-to-end-sequence.md`](3.4-end-to-end-sequence.md)

`internal/worktree` は symphony の bot / flow 両経路が使うオンディスク worktree ライフサイクルを管理するパッケージです。`wt` バイナリへの依存を排し、`git` を直接駆動します。

## EnsureMain

```go
func EnsureMain(ctx context.Context, owner, repo string, opts AddOptions) error
```

`<WorkspaceDir>/<repo>/main` が存在しなければ `https://github.com/<owner>/<repo>.git` から clone する。すでに `.git` を持つ valid なディレクトリが存在する場合は **no-op** として即座に nil を返す。

### 動作フロー

1. `<WorkspaceDir>/<repo>/main/.git` を確認 → 存在すれば no-op
2. `<WorkspaceDir>/<repo>/` ディレクトリを作成 (`os.MkdirAll`)
3. 認証情報を tmp gitconfig に書き込み (`writeTempGitConfig`)、`GIT_CONFIG_GLOBAL` で git に渡す
4. `git clone https://github.com/<owner>/<repo>.git <WorkspaceDir>/<repo>/main` を実行
5. 失敗した場合は `<WorkspaceDir>/<repo>/main` を `os.RemoveAll` してから wrapped error を返す

### Credential 注入の仕組み

token は **コマンドライン引数として渡さない** (`ps aux` にトークンが漏れる)。かわりに:

1. `os.CreateTemp` で 0600 の gitconfig ファイルを生成
2. `[http "https://github.com/"] extraheader = AUTHORIZATION: basic <base64(x-access-token:TOKEN)>` を書き込む
3. `GIT_CONFIG_GLOBAL=<tmpfile>` 環境変数で git に渡す
4. git プロセス終了後に tmp ファイルを `os.Remove` で削除 (defer cleanup)

token はオンディスクの origin URL にも埋め込まない (`git remote set-url` は呼ばない)。

### Lock の粒度

concurrent clone レースを防ぐため、**`<owner>/<repo>` 単位の in-process mutex** を使用する (`sync.Map[string]*sync.Mutex`)。

- 同一 repo への並行 `EnsureMain` 呼び出しは直列化される
- 異なる repo は互いにブロックしない

`AddIssueWorktree` も同じ mutex を取得するため、bot mention と flow runner が同時に同じ repo の worktree を作ろうとしても clone は 1 回だけ走る。

## AddIssueWorktree

```go
func AddIssueWorktree(ctx context.Context, opts AddOptions) (worktreePath, branch string, err error)
```

issue URL から `<repo>--feat-issue-<N>-<8hex>` ディレクトリと `feat/issue-<N>-<8hex>` ブランチを作成する。内部で `EnsureMain` を呼ぶため、呼び出し元が事前に clone を済ませる必要はない。

## Failure comment の stage 名

runner がプレ claude 失敗コメントを投稿する際に使う stage 名は以下のとおり:

| Stage | 意味 |
|-------|------|
| `worktree_ensure_clone` | `EnsureMain` が失敗 (clone 不能・認証エラー) |
| `worktree` | `AddIssueWorktree` が失敗 (branch 衝突・ディスク不足など) |

`worktree_ensure_clone` と `worktree` が別 stage になっているのは、clone 失敗 (リポジトリ URL / GitHub App 鍵の問題) と worktree 追加失敗 (ローカルディスク / ブランチ重複) を運用時にトリアージしやすくするためです。
