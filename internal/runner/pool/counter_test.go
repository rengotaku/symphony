package pool

import (
	"testing"

	"symphony/internal/metrics"
)

func TestTokenCounter_Update_Accumulates(t *testing.T) {
	c := &TokenCounter{}
	c.Update(metrics.ClaudeUsage{
		InputTokens:              6,
		OutputTokens:             184,
		CacheReadInputTokens:     18499,
		CacheCreationInputTokens: 16756,
	})
	c.Update(metrics.ClaudeUsage{
		InputTokens:              6,
		OutputTokens:             172,
		CacheReadInputTokens:     35255,
		CacheCreationInputTokens: 453,
	})

	if got, want := c.CumulativeInputTokens, int64(12); got != want {
		t.Errorf("CumulativeInputTokens = %d, want %d", got, want)
	}
	if got, want := c.CumulativeOutputTokens, int64(356); got != want {
		t.Errorf("CumulativeOutputTokens = %d, want %d", got, want)
	}
	if got, want := c.CumulativeCacheReadTokens, int64(53754); got != want {
		t.Errorf("CumulativeCacheReadTokens = %d, want %d", got, want)
	}
	if got, want := c.CumulativeCacheCreationTokens, int64(17209); got != want {
		t.Errorf("CumulativeCacheCreationTokens = %d, want %d", got, want)
	}
	if got, want := c.TurnCount, 2; got != want {
		t.Errorf("TurnCount = %d, want %d", got, want)
	}
}

func TestTokenCounter_Reset_ZeroesAllFields(t *testing.T) {
	c := &TokenCounter{
		CumulativeInputTokens:         100,
		CumulativeOutputTokens:        200,
		CumulativeCacheReadTokens:     300,
		CumulativeCacheCreationTokens: 400,
		TurnCount:                     5,
	}
	c.Reset()

	if c.CumulativeInputTokens != 0 ||
		c.CumulativeOutputTokens != 0 ||
		c.CumulativeCacheReadTokens != 0 ||
		c.CumulativeCacheCreationTokens != 0 ||
		c.TurnCount != 0 {
		t.Errorf("Reset did not zero all fields: %+v", c)
	}
}

func TestTokenCounter_ContextSize_ExcludesOutput(t *testing.T) {
	// PoC baseline_3 values: input=6, cache_read=35708, cache_creation=203,
	// output=180. ContextSize should be 6 + 35708 + 203 = 35917 (output
	// excluded because it does not consume the context window).
	c := &TokenCounter{}
	c.Update(metrics.ClaudeUsage{
		InputTokens:              6,
		OutputTokens:             180,
		CacheReadInputTokens:     35708,
		CacheCreationInputTokens: 203,
	})
	if got, want := c.ContextSize(), int64(35917); got != want {
		t.Errorf("ContextSize = %d, want %d (input+cache_read+cache_creation)", got, want)
	}
}

func TestTokenCounter_PhasesIndependent(t *testing.T) {
	// Sanity check that two distinct TokenCounter instances (one per
	// phase) do not share state. The phase=qa and phase=review pool
	// processes each own their own counter; this is mostly a defense
	// against accidentally introducing a package-level singleton.
	qa := &TokenCounter{}
	review := &TokenCounter{}

	qa.Update(metrics.ClaudeUsage{InputTokens: 10, OutputTokens: 20})
	review.Update(metrics.ClaudeUsage{InputTokens: 100, OutputTokens: 200})

	if qa.CumulativeInputTokens != 10 || review.CumulativeInputTokens != 100 {
		t.Errorf("phases not independent: qa=%d, review=%d",
			qa.CumulativeInputTokens, review.CumulativeInputTokens)
	}
}
