package metrics

import (
	"testing"
)

func TestClaudeUsage_TotalTokens(t *testing.T) {
	u := ClaudeUsage{
		InputTokens:              100,
		OutputTokens:             200,
		CacheReadInputTokens:     50,
		CacheCreationInputTokens: 30,
	}
	got := u.TotalTokens()
	want := int64(380)
	if got != want {
		t.Errorf("TotalTokens() = %d, want %d", got, want)
	}
}

func TestParseUsage_Valid(t *testing.T) {
	raw := []byte(`{
		"is_error": false,
		"result": "done",
		"usage": {
			"input_tokens": 1000,
			"output_tokens": 500,
			"cache_read_input_tokens": 200,
			"cache_creation_input_tokens": 100
		}
	}`)
	got := ParseUsage(raw)
	if got.InputTokens != 1000 {
		t.Errorf("InputTokens = %d, want 1000", got.InputTokens)
	}
	if got.OutputTokens != 500 {
		t.Errorf("OutputTokens = %d, want 500", got.OutputTokens)
	}
	if got.CacheReadInputTokens != 200 {
		t.Errorf("CacheReadInputTokens = %d, want 200", got.CacheReadInputTokens)
	}
	if got.CacheCreationInputTokens != 100 {
		t.Errorf("CacheCreationInputTokens = %d, want 100", got.CacheCreationInputTokens)
	}
	total := got.TotalTokens()
	if total != 1800 {
		t.Errorf("TotalTokens() = %d, want 1800", total)
	}
}

func TestParseUsage_Empty(t *testing.T) {
	got := ParseUsage(nil)
	if got.TotalTokens() != 0 {
		t.Errorf("ParseUsage(nil) TotalTokens = %d, want 0", got.TotalTokens())
	}
}

func TestParseUsage_EmptyBytes(t *testing.T) {
	got := ParseUsage([]byte{})
	if got.TotalTokens() != 0 {
		t.Errorf("ParseUsage([]) TotalTokens = %d, want 0", got.TotalTokens())
	}
}

func TestParseUsage_InvalidJSON(t *testing.T) {
	got := ParseUsage([]byte(`not json`))
	if got.TotalTokens() != 0 {
		t.Errorf("ParseUsage(invalid) TotalTokens = %d, want 0", got.TotalTokens())
	}
}

func TestParseUsage_NoUsageField(t *testing.T) {
	raw := []byte(`{"is_error": false, "result": "done"}`)
	got := ParseUsage(raw)
	// usage フィールドがなければゼロ値
	if got.TotalTokens() != 0 {
		t.Errorf("ParseUsage(no usage) TotalTokens = %d, want 0", got.TotalTokens())
	}
}

func TestParseUsage_ZeroTokens(t *testing.T) {
	raw := []byte(`{
		"usage": {
			"input_tokens": 0,
			"output_tokens": 0,
			"cache_read_input_tokens": 0,
			"cache_creation_input_tokens": 0
		}
	}`)
	got := ParseUsage(raw)
	if got.TotalTokens() != 0 {
		t.Errorf("TotalTokens() = %d, want 0", got.TotalTokens())
	}
}
