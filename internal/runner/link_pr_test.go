package runner

import (
	"strings"
	"testing"
)

func TestPRBodyClosesIssue(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		issue  int
		expect bool
	}{
		{"empty body", "", 42, false},
		{"plain Closes #N", "Closes #42", 42, true},
		{"lowercase closes", "closes #42", 42, true},
		{"Fixes keyword", "Fixes #42", 42, true},
		{"Resolves keyword", "Resolves #42", 42, true},
		{"different issue number", "Closes #41", 42, false},
		{"closing in mid-sentence", "This PR Closes #42 finally.", 42, true},
		{"no closing keyword", "Refs #42", 42, false},
		{"word boundary - foreclose should not match", "foreclose #42", 42, false},
		{"linked across newlines", "Some description\n\nCloses #42\n", 42, true},
		{"multi-digit", "Closes #1234", 1234, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := prBodyClosesIssue(tc.body, tc.issue)
			if got != tc.expect {
				t.Errorf("prBodyClosesIssue(%q, %d) = %v, want %v", tc.body, tc.issue, got, tc.expect)
			}
		})
	}
}

func TestAppendClosesLine(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		issue  int
		expect string
	}{
		{"empty body", "", 42, "Closes #42"},
		{"plain body", "Initial PR body", 42, "Initial PR body\n\nCloses #42"},
		{"body with trailing whitespace", "Initial PR body\n\n  ", 42, "Initial PR body\n\nCloses #42"},
		{"body ending with newline", "Body\n", 7, "Body\n\nCloses #7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := appendClosesLine(tc.body, tc.issue)
			if got != tc.expect {
				t.Errorf("appendClosesLine = %q, want %q", got, tc.expect)
			}
		})
	}
}

func TestFormatLinkReportComment(t *testing.T) {
	prURL := "https://github.com/owner/repo/pull/99"
	body := formatLinkReportComment(prURL, 42)

	if !strings.Contains(body, "## Symphony 自動リンク") {
		t.Errorf("expected report heading, got:\n%s", body)
	}
	if !strings.Contains(body, prURL) {
		t.Errorf("expected PR URL in comment, got:\n%s", body)
	}
	if !strings.Contains(body, "#42") {
		t.Errorf("expected issue number reference, got:\n%s", body)
	}
	if !strings.Contains(body, "Closes #42") {
		t.Errorf("expected `Closes #42` mention in report body, got:\n%s", body)
	}
}
