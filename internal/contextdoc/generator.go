package contextdoc

import (
	"fmt"
	"sort"
	"strings"
)

// BuildIndexMarkdown renders the parent issue summary (`_index.md`) from the
// fetched issue tree. The template follows the AI-only schema agreed in
// issue #261: Status / Goal / Adopted Design / Rejected Alternatives /
// Decision Log / Sub-issues / Invariants / References.
//
// This MVP fills the content sections with **placeholder hints** plus the
// raw issue body verbatim so Claude has the source material at hand and a
// canonical section layout to update. A future PR (tracked in #261's
// follow-up) will replace the raw body with a Claude-summarized version
// after the doc is first written.
func BuildIndexMarkdown(tree *Tree) []byte {
	var b strings.Builder
	parent := tree.TopLevel
	fmt.Fprintf(&b, "# %s (#%d)\n\n", parent.Title, parent.Number)
	fmt.Fprintf(&b, "_owner/repo: %s/%s_  \n", parent.Owner, parent.Repo)
	fmt.Fprintf(&b, "_state: %s_\n\n", parent.State)

	b.WriteString("<!--\n")
	b.WriteString("AI-only context document for issue " + fmt.Sprintf("#%d", parent.Number) + ".\n")
	b.WriteString("Purpose: (a) compaction recovery, (b) hand-off continuity, (c) progress tracking.\n")
	b.WriteString("Maintained by Claude; humans do not read this file.\n")
	b.WriteString("-->\n\n")

	b.WriteString("## Status\n\n")
	b.WriteString("<!-- 最新フェーズの 1 行サマリ、または CLOSED -->\n\n")

	b.WriteString("## Goal\n\n")
	b.WriteString("<!-- なぜこの issue が存在するか。3〜5 行 -->\n\n")

	b.WriteString("## Adopted Design\n\n")
	b.WriteString("<!-- 選択した設計・方針 -->\n\n")

	b.WriteString("## Rejected Alternatives\n\n")
	b.WriteString("<!-- 各案と却下理由 1 行 -->\n\n")

	b.WriteString("## Decision Log\n\n")
	b.WriteString("<!-- cross-cutting な決定のみ。sub-issue 内で完結する決定はここに書かない -->\n")
	b.WriteString("| # | 論点 | 決定 | 日付 |\n")
	b.WriteString("|---|------|------|------|\n\n")

	b.WriteString("## Sub-issues\n\n")
	if len(tree.Children) == 0 {
		b.WriteString("_（sub-issue 無し）_\n\n")
	} else {
		b.WriteString("| # | タイトル | 状態 | 要点 |\n")
		b.WriteString("|---|----------|------|------|\n")
		// stable sort by issue number so re-runs produce the same diff
		sorted := make([]Issue, len(tree.Children))
		copy(sorted, tree.Children)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Number < sorted[j].Number })
		for _, c := range sorted {
			title := escapePipe(c.Title)
			fmt.Fprintf(&b, "| #%d | %s | %s | <!-- 要点 --> |\n", c.Number, title, c.State)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Invariants\n\n")
	b.WriteString("<!-- closed sub-issue が確立した制約・I/F。後続が前提として読む情報のみ -->\n\n")

	b.WriteString("## References\n\n")
	fmt.Fprintf(&b, "- Issue: https://github.com/%s/%s/issues/%d\n", parent.Owner, parent.Repo, parent.Number)
	b.WriteString("\n")

	// Raw body is included as the source-of-truth fallback so Claude can
	// summarise into the structured sections above even if the live GitHub
	// API is unreachable on a later run.
	b.WriteString("---\n\n")
	b.WriteString("## Raw issue body\n\n")
	if strings.TrimSpace(parent.Body) == "" {
		b.WriteString("_（本文無し）_\n")
	} else {
		b.WriteString(parent.Body)
		if !strings.HasSuffix(parent.Body, "\n") {
			b.WriteString("\n")
		}
	}

	return []byte(b.String())
}

// BuildSubIssueMarkdown renders one sub-issue file (`<number>.md`). The
// schema mirrors the agreed structure: Status / DoD / 実装詳細 / テスト結果 /
// 局所的な設計決定. The raw body is included verbatim as source material.
func BuildSubIssueMarkdown(sub Issue) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (#%d)\n\n", sub.Title, sub.Number)
	fmt.Fprintf(&b, "_owner/repo: %s/%s_  \n", sub.Owner, sub.Repo)
	fmt.Fprintf(&b, "_state: %s_\n\n", sub.State)

	b.WriteString("<!--\n")
	b.WriteString("AI-only sub-issue context document.\n")
	b.WriteString("Purpose: (a) compaction recovery, (b) hand-off continuity, (c) progress tracking.\n")
	b.WriteString("-->\n\n")

	b.WriteString("## Status / DoD\n\n")
	b.WriteString("<!-- 現在の状態と DoD 要約 -->\n\n")

	b.WriteString("## 実装詳細\n\n")
	b.WriteString("<!-- 担当 Claude の作業コンテキスト -->\n\n")

	b.WriteString("## テスト結果・実測値\n\n")
	b.WriteString("<!-- close 時に Invariants へ昇格判断する根拠 -->\n\n")

	b.WriteString("## 局所的な設計決定\n\n")
	b.WriteString("<!-- 親に上げない。この sub-issue 内で完結 -->\n\n")

	b.WriteString("## References\n\n")
	fmt.Fprintf(&b, "- Issue: https://github.com/%s/%s/issues/%d\n", sub.Owner, sub.Repo, sub.Number)
	b.WriteString("\n")

	b.WriteString("---\n\n")
	b.WriteString("## Raw issue body\n\n")
	if strings.TrimSpace(sub.Body) == "" {
		b.WriteString("_（本文無し）_\n")
	} else {
		b.WriteString(sub.Body)
		if !strings.HasSuffix(sub.Body, "\n") {
			b.WriteString("\n")
		}
	}

	return []byte(b.String())
}

// escapePipe replaces "|" with "\\|" so issue titles can be safely embedded
// in markdown table cells without breaking the column alignment.
func escapePipe(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}
