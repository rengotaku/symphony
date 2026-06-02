package runner

import (
	"strings"
	"testing"
)

func TestHashSessionID_emptyReturnsEmpty(t *testing.T) {
	if got := HashSessionID(""); got != "" {
		t.Errorf("expected empty for empty input, got %q", got)
	}
}

func TestHashSessionID_knownValue(t *testing.T) {
	// SHA-256("abc") = ba7816bf8f01cfea... → first 8 hex chars = ba7816bf
	got := HashSessionID("abc")
	if got != "ba7816bf" {
		t.Errorf("expected ba7816bf, got %q", got)
	}
}

func TestHashSessionID_eightHexChars(t *testing.T) {
	got := HashSessionID("some-session-uuid")
	if len(got) != 8 {
		t.Errorf("expected 8 chars, got %d: %q", len(got), got)
	}
	for _, c := range got {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Errorf("expected lowercase hex, got %q", got)
		}
	}
}

func TestHashSessionID_deterministicSameInput(t *testing.T) {
	sid := "00000000-0000-0000-0000-000000000001"
	first := HashSessionID(sid)
	second := HashSessionID(sid)
	if first != second {
		t.Errorf("expected same output for same input, got %q and %q", first, second)
	}
}

func TestHashSessionID_differentInputsDifferentOutputs(t *testing.T) {
	a := HashSessionID("session-a")
	b := HashSessionID("session-b")
	if a == b {
		t.Errorf("expected different hashes, both got %q", a)
	}
}

func TestAppendSessionFooter_emptySessionIDNoChange(t *testing.T) {
	body := "some body text"
	if got := AppendSessionFooter(body, ""); got != body {
		t.Errorf("expected unchanged body, got %q", got)
	}
}

func TestAppendSessionFooter_appendsFooter(t *testing.T) {
	got := AppendSessionFooter("some body", "test-session")
	if !strings.Contains(got, "<sub>session:") {
		t.Errorf("expected session footer, got %q", got)
	}
	if !strings.HasSuffix(got, "</sub>") {
		t.Errorf("expected footer at end, got %q", got)
	}
}

func TestAppendSessionFooter_idempotent(t *testing.T) {
	body := "some body"
	once := AppendSessionFooter(body, "test-session")
	twice := AppendSessionFooter(once, "test-session")
	if once != twice {
		t.Errorf("expected idempotent: first=%q second=%q", once, twice)
	}
}

func TestAppendSessionFooter_containsKnownHash(t *testing.T) {
	// HashSessionID("abc") == "ba7816bf"
	got := AppendSessionFooter("body", "abc")
	if !strings.Contains(got, "`ba7816bf`") {
		t.Errorf("expected hash ba7816bf in footer, got %q", got)
	}
}

func TestAppendSessionFooter_preservesOriginalBody(t *testing.T) {
	original := "## Symphony runner failed\n\n- Exit code: `1`"
	got := AppendSessionFooter(original, "some-session")
	if !strings.HasPrefix(got, original) {
		t.Errorf("expected original body as prefix, got %q", got)
	}
}

func TestAppendSessionFooter_separatorIsTwoNewlines(t *testing.T) {
	got := AppendSessionFooter("body", "test")
	parts := strings.SplitN(got, "\n\n", 2)
	if len(parts) != 2 {
		t.Errorf("expected two newlines before footer, got %q", got)
	}
	if parts[0] != "body" {
		t.Errorf("expected original body before separator, got %q", parts[0])
	}
}
