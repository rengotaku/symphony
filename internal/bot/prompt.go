package bot

import (
	"fmt"
	"strings"
)

// IssueContext is the per-turn input the prompt builder needs. It is
// intentionally narrow: with `claude --resume <session>` the model already
// holds the full thread context from prior turns, and on a first turn the
// model fetches the issue/PR body itself via `gh api ...`. Re-rendering
// title / body / history into every prompt would only duplicate context
// the model already has (or can fetch on demand) and would burn tokens
// against the cost cap.
//
// What the prompt MUST carry on every turn:
//   - The thread to reply on, so the model targets the right
//     `gh api .../comments` endpoint.
//   - The verbatim mention text, so the model sees exactly what the
//     human said this turn (no truncation, no rewording).
//
// Mode / BotName / IssueTitle / IssueBody / History are not used here;
// role guidance is delivered via ~/.claude/rules/role.md (mode-specific
// bind in the sandbox), and bot identity reaches the model through the
// mention text itself ("@symphony-bot-rengotaku ...").
type IssueContext struct {
	Thread  ThreadKey
	Trigger MentionEvent
}

// BuildPrompt renders the per-turn instruction piped to `claude -p` over
// stdin. Output shape (Japanese is the team's working language for bot
// directives; the role file tells claude to mirror the user's language in
// the actual reply):
//
//	下記のメンションを確認して owner/repo#42 (issue) にコメントで返信せよ。
//
//	@alice:
//	@symphony-bot-rengotaku なんで CI が落ちてる？
//
// PR-direct mentions (#37) carry Source = PR while Thread = parent Issue;
// we route on Trigger.ResolvedSource so the model replies in the surface
// the user is actually looking at.
func BuildPrompt(ctx IssueContext) string {
	target := ctx.Trigger.ResolvedSource()
	label := "issue"
	switch ctx.Trigger.SourceKind {
	case SourceKindPRConversation, SourceKindPRReviewLine:
		label = "PR"
	}

	author := strings.TrimSpace(ctx.Trigger.AuthorLogin)
	if author == "" {
		author = "unknown"
	}
	body := strings.TrimSpace(ctx.Trigger.Body)

	return fmt.Sprintf(
		"下記のメンションを確認して %s (%s) にコメントで返信せよ。\n\n@%s:\n%s\n",
		target.String(), label, author, body,
	)
}

// BuildSalvageRetryPrompt is the #50 salvage retry prompt. It is sent
// over a `claude -p --resume <session>` call after the first turn
// finished with no recorded GitHub/git write action AND an empty reply
// (i.e. the user is still staring at a silent thread).
//
// The prompt deliberately avoids "do more work" framing. Re-running the
// original mention would risk an infinite no-op loop on threads where
// the model has decided the request is unactionable. Instead we ask
// claude to commit to one of three outcomes and post AT MOST one
// status comment so the user always sees something:
//
//	(1) the previous turn already completed the work → say nothing
//	    (the existing artifact is the answer; a duplicate would just
//	    be noise).
//	(2) the previous turn tried and was blocked → post a 1-line
//	    "対応できませんでした / 理由: <…>" comment.
//	(3) the previous turn judged the mention as needing no further
//	    action (chit-chat, ack-only) → post a 1-line "確認しました /
//	    追加対応は不要と判断しました" comment.
//
// When claude picks (2) or (3) record-action.sh sees the
// `gh issue comment` (or equivalent) Bash call and the salvage flag
// stays cleared on the second turn. When claude picks (1) the flag
// stays set; the dispatcher detects that and posts the generic
// fallback so the user is never left silent.
func BuildSalvageRetryPrompt(ev MentionEvent) string {
	target := ev.ResolvedSource()
	author := strings.TrimSpace(ev.AuthorLogin)
	if author == "" {
		author = "unknown"
	}
	return fmt.Sprintf(
		`直前のターンで GitHub/git の書き込み (コメント / コミット / push / PR 編集) が一切記録されなかった。
以下のいずれか 1 つの判断を行い、対応する操作だけを実行せよ。新たな調査・実装・修正は禁止する。

(1) すでに依頼内容を完了済みだった場合
    → 何もしない。新規コメントもコミットも push も禁止。

(2) 作業を試みたが失敗・ブロックされた場合
    → %s に %s 宛の 1 通だけコメントせよ。本文は次の 1 行に限定する。
       "@%s 〜のため対応できませんでした。理由: <短い理由>"

(3) 意図的に応答不要と判断した（雑談 / ack のみ等）場合
    → %s に %s 宛の 1 通だけコメントせよ。本文は次の 1 行に限定する。
       "@%s 確認しました。追加対応は不要と判断しました。"

判断と、最大 1 通のコメント送信以外は一切行うな。
`,
		target.String(), author, author,
		target.String(), author, author,
	)
}
