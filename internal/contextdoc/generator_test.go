package contextdoc

import (
	"strings"
	"testing"
)

func TestBuildIndexMarkdown(t *testing.T) {
	tree := &Tree{
		TopLevel: Issue{
			Owner: "o", Repo: "r", Number: 100,
			Title: "Parent | issue",
			Body:  "parent body content",
			State: "open",
		},
		Children: []Issue{
			{Owner: "o", Repo: "r", Number: 110, Title: "sub1", Body: "b1", State: "open"},
			{Owner: "o", Repo: "r", Number: 120, Title: "sub2", Body: "b2", State: "closed"},
		},
	}
	got := string(BuildIndexMarkdown(tree))

	for _, want := range []string{
		"# Parent | issue (#100)", // title heading (heading retains pipe verbatim)
		"## Status",
		"## Goal",
		"## Adopted Design",
		"## Rejected Alternatives",
		"## Decision Log",
		"## Sub-issues",
		"## Invariants",
		"## References",
		"| #110 | sub1 | open |",
		"| #120 | sub2 | closed |",
		"parent body content",
		"https://github.com/o/r/issues/100",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("index markdown missing %q\nfull:\n%s", want, got)
		}
	}
}

func TestBuildIndexMarkdown_NoChildren(t *testing.T) {
	tree := &Tree{
		TopLevel: Issue{Owner: "o", Repo: "r", Number: 50, Title: "solo", Body: "b", State: "open"},
	}
	got := string(BuildIndexMarkdown(tree))
	if !strings.Contains(got, "sub-issue 無し") {
		t.Errorf("expected 'sub-issue 無し' marker, got:\n%s", got)
	}
}

func TestBuildSubIssueMarkdown(t *testing.T) {
	sub := Issue{Owner: "o", Repo: "r", Number: 218, Title: "child", Body: "child body", State: "closed"}
	got := string(BuildSubIssueMarkdown(sub))
	for _, want := range []string{
		"# child (#218)",
		"## Status / DoD",
		"## 実装詳細",
		"## テスト結果・実測値",
		"## 局所的な設計決定",
		"child body",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sub markdown missing %q\nfull:\n%s", want, got)
		}
	}
}
