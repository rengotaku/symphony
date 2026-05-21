// Package pool tracks per-(issue, phase) Claude token usage in the long-running
// pool process model (#216 / #219) and decides when to inject `/compact` to
// shrink the in-process conversation context before it hits the model's
// context window.
//
// This package is intentionally scoped narrowly to "threshold detection +
// compact directive emission". Pool lifecycle (spawn / evict / destroy) is
// handled by #220, the on-demand fallback path is #221, observability is
// #223, and the dispatcher wiring is a later PR.
package pool

import "symphony/internal/metrics"

// TokenCounter accumulates Claude usage across multiple turns of a single
// pool process (one (issue, phase) pair). It is not safe for concurrent
// updates — the caller (PoolManager, #220) is expected to drive it serially
// from the same goroutine that owns the claude stdin/stdout streams.
type TokenCounter struct {
	CumulativeInputTokens         int64
	CumulativeOutputTokens        int64
	CumulativeCacheReadTokens     int64
	CumulativeCacheCreationTokens int64
	TurnCount                     int
}

// Update accumulates a single result-event usage payload into the counter.
func (c *TokenCounter) Update(u metrics.ClaudeUsage) {
	c.CumulativeInputTokens += u.InputTokens
	c.CumulativeOutputTokens += u.OutputTokens
	c.CumulativeCacheReadTokens += u.CacheReadInputTokens
	c.CumulativeCacheCreationTokens += u.CacheCreationInputTokens
	c.TurnCount++
}

// Reset zeroes all accumulators. Called after a `/compact` completes so the
// next threshold evaluation starts from the freshly compressed context.
func (c *TokenCounter) Reset() {
	c.CumulativeInputTokens = 0
	c.CumulativeOutputTokens = 0
	c.CumulativeCacheReadTokens = 0
	c.CumulativeCacheCreationTokens = 0
	c.TurnCount = 0
}

// ContextSize approximates the prompt size delivered to the model on the
// most recent turn — i.e. the size the prompt cache plus fresh input
// occupies in the context window. We sum input + cache_read + cache_creation
// because all three slots contribute to the context the model sees;
// output_tokens are emitted by the model and do not consume the window.
//
// This is intentionally a cumulative sum across turns, not "the last turn's
// snapshot", because Claude's prompt cache layout means subsequent turns'
// cache_read values overlap with prior turns'. Using the cumulative figure
// gives a conservative over-estimate that biases toward earlier compaction
// — exactly the behavior we want when the cost of a missed compaction is
// hitting the hard context limit mid-turn.
func (c *TokenCounter) ContextSize() int64 {
	return c.CumulativeInputTokens + c.CumulativeCacheReadTokens + c.CumulativeCacheCreationTokens
}
