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

	// ExitPlanModeGuard when true causes BuildPrompt to prepend a guard
	// instruction that prevents Claude from treating the incoming message
	// as a plan approval/rejection (#435 案1). Set by the dispatcher on
	// resume turns of implementation (streaming) workflows where Claude's
	// plan-first workflow could otherwise stall with "Plan was not approved".
	ExitPlanModeGuard bool
}

// exitPlanModeGuardText is prepended to the user prompt on resume turns of
// implementation workflows (#435 案1). It signals that the incoming message
// is the user's direct reply, not a plan approval/rejection input.
// Belt-and-suspenders with the --append-system-prompt inhibitor injected by
// runner.BuildAppendSystemPrompt (#435 案2).
const exitPlanModeGuardText = "[注意: この入力は plan 承認待ちの入力ではなく、ユーザーからの直接の回答です。ExitPlanMode は呼び出さないでください。直接実装または回答に進んでください。]"

// BuildPrompt renders the per-turn instruction piped to `claude -p` over
// stdin. Behavioral rules (output reply text only; no direct GitHub posting)
// are covered by sandbox/CLAUDE.md loaded as system context, so the prompt
// carries only the per-invocation specifics:
//
//	owner/repo#42 (issue)
//
//	@alice:
//	@symphony-bot-rengotaku なんで CI が落ちてる？
//
// PR-direct mentions (#37) carry Source = PR while Thread = parent Issue;
// we route on Trigger.ResolvedSource so the model replies in the surface
// the user is actually looking at.
//
// When ctx.ExitPlanModeGuard is true, the guard text is prepended so Claude
// reads the inhibitor before the user's message (#435 案1).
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

	prompt := fmt.Sprintf(
		"%s (%s)\n\n@%s:\n%s\n",
		target.String(), label, author, body,
	)
	if ctx.ExitPlanModeGuard {
		prompt = exitPlanModeGuardText + "\n\n" + prompt
	}
	return prompt
}

// BuildSalvageRetryPrompt is the #50 salvage retry prompt. It is sent
// over a `claude -p --resume <session>` call after the first turn
// finished with no recorded GitHub/git write action AND an empty reply
// (i.e. the user is still staring at a silent thread).
//
// The prompt deliberately avoids "do more work" framing. Re-running the
// original mention would risk an infinite no-op loop on threads where
// the model has decided the request is unactionable. Instead we ask
// claude to commit to one of three outcomes and output AT MOST one
// line of reply text (daemon posts it):
//
//	(1) the previous turn already completed the work → output nothing
//	    (the existing artifact is the answer; a duplicate would just
//	    be noise).
//	(2) the previous turn tried and was blocked → output a 1-line
//	    "対応できませんでした / 理由: <…>" text.
//	(3) the previous turn judged the mention as needing no further
//	    action (chit-chat, ack-only) → output a 1-line "確認しました /
//	    追加対応は不要と判断しました" text.
//
// Plan B (#253): claude must NOT call `gh issue comment` directly.
// It outputs the reply text only; daemon posts it via postReply.
// When claude picks (1) the dispatcher detects empty Reply and posts
// the generic fallback so the user is never left silent.
func BuildSalvageRetryPrompt(ev MentionEvent) string {
	target := ev.ResolvedSource()
	author := strings.TrimSpace(ev.AuthorLogin)
	if author == "" {
		author = "unknown"
	}
	const tmpl = "直前のターンで GitHub/git の書き込み (コメント / コミット / push / PR 編集) が一切記録されなかった。\n" +
		"以下のいずれか 1 つの判断を行い、対応する操作だけを実行せよ。新たな調査・実装・修正は禁止する。\n\n" +
		"(1) すでに依頼内容を完了済みだった場合\n" +
		"    → 何もしない。テキスト出力も禁止。\n\n" +
		"(2) 作業を試みたが失敗・ブロックされた場合\n" +
		"    → 次の 1 行だけを出力せよ（GitHub への直接コメント投稿は禁止。daemon が %s に投稿する）。\n" +
		"       \"@%s 〜のため対応できませんでした。理由: <短い理由>\"\n\n" +
		"(3) 意図的に応答不要と判断した（雑談 / ack のみ等）場合\n" +
		"    → 次の 1 行だけを出力せよ（GitHub への直接コメント投稿は禁止。daemon が %s に投稿する）。\n" +
		"       \"@%s 確認しました。追加対応は不要と判断しました。\"\n\n" +
		"判断と、最大 1 行のテキスト出力以外は一切行うな。\n"
	return fmt.Sprintf(tmpl,
		target.String(), author,
		target.String(), author,
	)
}
