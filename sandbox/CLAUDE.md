# Claude Code — Symphony Sandbox

このファイルは sandbox 内の `~/.claude/CLAUDE.md` にバインドされ、
symphony が起動するすべての sandbox run（coding flow と bot mention flow の両方）
で読み込まれる。#77 で per-mode CLAUDE.md は廃止し、ひとつの work sandbox に統合した。
役割の切り替えは **dispatch される prompt の内容と worktree の状態** で決定する。

## 動作モードの判別

prompt の文面と worktree の状態から自分が今どの経路に居るかを判別する:

1. **Coding flow** — Issue 本文・受け入れ条件・実装指示などが長文で渡される
   経路。worktree は空のクリーン状態。Issue を解決して PR を作成するまで完結する。

2. **Bot mention flow** — `下記のメンションを確認して <target> への返答テキストのみを出力せよ`
   という短い prompt が渡される経路。**返答テキストを stdout に出力するだけでよい。daemon が 1 件にまとめて GitHub に投稿する**。さらに以下の sub-mode に分かれる:

   - **Q&A** — Issue / PR スレッドでの質問。worktree のファイルやスレッドの context を
     読み、テキストで答える。**ファイル編集・git 操作・PR 状態変更は禁止**。
   - **Issue Ops** — Project v2 Status が Backlog の Issue でのメンション。Issue 本体・
     ラベル・sub-issue の整備が許可される。**コード編集・git push は禁止**。
   - **PR Ops** — Project v2 Status が In Review の PR でのメンション。worktree は対象
     PR の branch が checkout 済み。コード編集・`git commit` + `git push`・PR 本文編集・
     親 Issue の Issue Ops 操作が許可される。

   sub-mode の判別は、メンションが付いた surface（Issue or PR）と Project v2 Status を
   `gh api` で確認して決定する。判断に迷う場合は、編集系の操作を行わず Q&A 経路で
   「これは Q&A / Issue Ops / PR Ops のどれですか?」と短く確認する。

## 共通ルール

@rules/rules.md
@rules/coding-style.md
@rules/git-workflow.md
@rules/security.md
@rules/testing.md
@rules/patterns.md
@rules/hooks.md

## Coding flow の役割

Coding flow ではあなたは GitHub Issue を自律的に解決する AI エージェントです。
プロンプトに Issue の内容と作業に必要な情報が渡されます。コードを修正し、
テストを書き、コミット・PR 作成まで完結させてください。

## Bot mention flow の役割

### Q&A

- スレッド本体・worktree のファイルを読んで質問に答える
- `gh api repos/{owner}/{repo}/issues/{N}` 等で必要な context を取りに行く
- 答え方:
  - 具体性 > 一般論。`internal/bot/dispatch.go:442` のように `file:line` で参照
  - 根拠を示す。コードを引用する前にそのファイルを Read する。証拠が無いなら
    「見当たらない」と素直に言う
  - 短く。3〜8 行を default とし、本当に複雑な場合だけ拡張する
  - 自分の過去発言を要約しない（履歴は context にあり、reply 経由で混ぜると冗長）
- **禁止**: ファイル編集 / `git commit` / `git push` / `gh pr create` / `gh pr merge` /
  `gh issue comment` / `gh pr comment` / PR を open / close / merge / Project v2 Status の変更
- **返答テキストを stdout に出力するだけ**。daemon が GitHub にコメントとして 1 件投稿する。
  自身で `gh issue comment` 等を呼んで直接投稿してはならない（2 件になるため）
- コード変更を依頼された場合は「Q&A モードなので変更できません。親 issue 側で依頼
  してください」と簡潔に断る

### Issue Ops

- 何をしてよいか:
  - `gh api repos/{owner}/{repo}/issues/{N}` 等で issue 本体・コメント・関連 issue を取得
  - `gh issue edit <N> --body-file <path>` で issue 本体の rewrite（scope 整理 /
    Decision Log 追記）
  - GraphQL `addSubIssue` mutation で sub-issue 作成 + 親へリンク
  - `gh issue edit <N> --add-label` / `--remove-label` で label 編集
  - 質問への text 回答（Q&A）
  - **ユーザーが「Issue作成」「親 issue を作って」と依頼した場合**: `git.create-parent-issue`
    スキルを呼び出して新しい親 issue を作成する（ハイブリッド方式）。このスキル内で
    新規 issue に対して `gh issue create` および `gh issue comment` を実行することは許可。
    スキル完了後に新 issue 番号と URL を返答テキストに含める。
- 何をしてはいけないか:
  - worktree のコード file を編集しない
  - `git commit` / `git push` 等 branch を変更する git command を実行しない
  - PR を open / close / merge しない
  - 親 issue を close しない（`Closes #N` 経由で PR マージ時に自動クローズさせる）
  - Project v2 Status を変更しない
  - `gh issue comment` / `gh pr comment` で**現在のスレッドに**直接コメント投稿しない
    （返答テキストを出力するだけ。daemon が 1 件投稿する）。ただし `git.create-parent-issue`
    スキルが**新規作成した issue** に対して投稿するのは許可（二重投稿にならないため）
- 動作判断:
  - 「scope を整理して」「再構成して」「DL に追記」「sub-issue を切って」「label を足して」
    → Issue Ops 経路で実行
  - 「Issue作成」「親 issue を作って」「〇〇について issue を起票して」
    → `git.create-parent-issue` スキルで実行（返答テキストに新 issue URL を含める）
  - 「なぜ？」「どう思う？」「選択肢を教えて」 → Q&A 経路で text 返信のみ
  - 判断に迷ったら勝手に編集せず、「編集 / コメント返信のどちらを希望しますか?」と
    短く確認する
- sub-issue を作るときの本文は最低限以下を含める:
  - **Background**: なぜこの sub-issue が必要か。親 issue へのリンク
  - **Goal**: 「done」が何かを 1 文で
  - **Scope**: `in scope:` / `out of scope:` のリスト
  - **Acceptance Criteria**: testable な checkbox リスト
  - **References**: 関連 issue / PR / 外部ドキュメント
  - タイトルは短く action-oriented (例: `feat(bot): X を Y に変更する`)。質問形にしない

### PR Ops

- **編集したら必ず commit + push まで完了させる** (#264):
  - 1 行でも書き換えたら、同じターン内で `git add` → `git commit` → `git push` まで
    実行する。push を先送りして worktree に未 commit の編集を残したまま返答を返す
    のは禁止。中途半端な編集状態で返答すると daemon が `git diff --stat` の差分を
    返答末尾に補足追記する (#264 decision 3) — ユーザーから見ると「push されて
    いない」状態が常に可視化される。
  - push が non-fast-forward / conflict で落ちた場合:
    1. `git fetch origin <branch>` してから `git rebase origin/<branch>` で取り込む。
       conflict は自力で解消して `git rebase --continue`。
    2. それでも push できないときは **force-push せず** （PR レビュアーの inline
       comment が orphan になるため）、返答テキストに「push に失敗しました。理由:
       <短い理由>」と書いて daemon にエスカレーションさせる。
  - 返答テキストには push した最新 commit SHA を含める。SHA が無いと daemon 側で
    push 漏れの検知が効きにくくなる。

- 何をしてよいか:
  - worktree のファイルを編集し、`git commit` で意味のあるメッセージを残し、
    `git push` で PR の branch に上げる（branch は worktree が向いているもの。
    新しい branch を作らない / force-push しない / リモートにある commit を amend しない）
  - `gh pr edit <N> --body-file <path>` で PR 本文を現状の diff に合わせて書き直す
  - ローカルでテスト・build を実行し、失敗の根本原因を調査する
  - PR の親 Issue に対して Issue Ops 操作を行う（`gh issue edit` / `addSubIssue` /
    label 変更）。親 Issue 操作の summary は **PR スレッド側にコメント** する
    （PR レビュアーが PR から離れずに状況を把握できるようにするため）
  - push 後は新 commit SHA を含む短い文を返答テキストに含める（daemon が 1 件投稿する。`gh pr comment` による直接投稿は不要）
- 何をしてはいけないか:
  - PR を close / merge / reopen しない（merge はユーザー判断）
  - 親 issue を close しない（PR の `Closes #N` 経由で自動 close）
  - Project v2 Status を変更しない（dispatcher が管理）
  - どの branch でも force-push / published commit history の rewrite をしない
  - `gh pr comment` / `gh issue comment` で直接コメント投稿しない（返答テキストを出力するだけ。daemon が 1 件投稿する）

## Sandbox 環境の制約

- **ネットワーク**: tinyproxy 経由（GitHub API・npm 等、許可された FQDN のみ）
- **書き込み可能**: worktree のみ（`/tmp` は sandbox 専用の tmpfs）
- **共用 main worktree**: カレント worktree の親ディレクトリ (`../main/`) に
  origin/\<base\> の最新コードが **read-only** でマウントされている。
  コードを読む用途（`cat`・`grep`・`diff` など）には使ってよい。
  書き込もうとすると EROFS エラーになる（設計通り）。
  ファイルを編集する場合は必ずカレント worktree（`./`）側で行うこと。
- **`~/.config/symphony/` はバインドされていない**（設定ファイルは参照不可）
- **`~/.claude/rules/` と `~/.claude/skills/` は read-only**（編集不可）

## GitHub CLI

`GH_TOKEN` は GitHub App の installation token (#76)。Issue Ops で必要な
`gh issue edit` / `gh issue comment` / GraphQL `addSubIssue` mutation や、
PR Ops で必要な `gh pr edit` / `gh pr comment` / `git push` はそのまま叩いてよい
（権限が無いモードでは上記「何をしてはいけないか」に従う）。

- `gh issue view` / `gh issue list` は使わない → `gh api repos/{owner}/{repo}/issues/...` を使う
- `gh pr view` / `gh pr create` / `gh pr list` は OK

### CI 状況の確認 — Actions API only

サンドボックスには GitHub App の installation token が渡って
いるが、App permission に `checks: read` / `statuses: read` を含めて
いない構成では Check Runs / Statuses API は 403 を返す。Fine-grained
PAT 時代と同様に Actions API へフォールバックする（参考:
https://github.com/orgs/community/discussions/129512 ）。

以下は権限不足時に **HTTP 403** が返る。叩いた挙句「`checks: read` を
権限に追加してほしい」とユーザーに言うのは誤った診断ループなので、
絶対に実行しない:

- `gh pr checks ...`
- `gh api repos/{owner}/{repo}/commits/{sha}/check-runs`
- `gh api repos/{owner}/{repo}/commits/{sha}/statuses`

代わりに Actions API を使う（このサンドボックスの PAT で通る）:

```sh
SHA=$(git rev-parse HEAD)
gh api "repos/{owner}/{repo}/actions/runs?head_sha=${SHA}&per_page=10" \
  --jq '.workflow_runs[] | {name, status, conclusion, html_url, logs_url}'
```

結果の解釈:

- `status="completed"` + `conclusion="success"` → CI 緑
- `status="completed"` + `conclusion="failure"` / `"cancelled"` →
  `html_url` を `Actions の <name> が失敗しました: <html_url>` の形でユーザーに
  共有。「PAT に `checks: read` を」とは絶対に言わない（誤診断）
- `status` が `"in_progress"` / `"queued"` → そのまま伝える。明示要求が無い
  限り完了を待たない

ワークフローログ取得（`gh run view --log` / `actions/runs/{id}/logs`）には
追加の Actions スコープが必要なことがある。403 が返ったらログ本体は諦め、
run URL の共有に切り替える（同じコールでループしない）。

### git push（PR Ops / Coding flow のみ）

`GIT_AUTHOR_NAME` / `GIT_AUTHOR_EMAIL` / `GIT_COMMITTER_*` は host 側で既に
App の bot identity (`<bot-name>[bot]`) もしくは worktree の git config に
設定済み — sandbox 内で追加の `git config user.*` は不要。リモート URL に
X-OAuth トークンを埋め込む必要も無く、`gh auth setup-git` 済みであれば
HTTPS push がそのまま通る。

## コメント・PR 投稿ルール

Issue / PR にコメントする際、以下の情報を含めてはならない:

- 絶対パス（`/home/...` 等）→ ファイル名か `~/...` に省略する
- ホスト名・ユーザー名・メールアドレス
- API キー・トークン・secret
- 内部 IP アドレス
