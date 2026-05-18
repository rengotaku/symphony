package bot

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTasksLinkFetchHelper verifies ParseTasksLinkMarker extracts the comment_id correctly.
func TestTasksLinkFetchHelper(t *testing.T) {
	body := `# Issue Title

Some content.

<!-- symphony:tasks-link comment_id=12345 generated_at=2026-05-18T10:00:00Z model=opus -->`

	id, ok := ParseTasksLinkMarker(body)
	require.True(t, ok, "expected to find tasks-link marker")
	assert.Equal(t, int64(12345), id)
}

// TestTasksLinkFetchHelper_NotFound verifies ParseTasksLinkMarker returns false when
// no marker is present.
func TestTasksLinkFetchHelper_NotFound(t *testing.T) {
	body := "# Issue Title\n\nNo marker here."
	_, ok := ParseTasksLinkMarker(body)
	assert.False(t, ok)
}

// TestUpsertTasksLink_AppendsWhenAbsent verifies UpsertTasksLink appends the marker
// when none exists.
func TestUpsertTasksLink_AppendsWhenAbsent(t *testing.T) {
	body := "# Title\n\nContent."
	ts := time.Date(2026, 5, 18, 10, 0, 0, 0, time.UTC)
	result := UpsertTasksLink(body, 99, ts, "opus")
	assert.Contains(t, result, "<!-- symphony:tasks-link comment_id=99")
	assert.Contains(t, result, "model=opus")
	// Only one marker.
	count := 0
	for _, line := range splitLines(result) {
		if len(line) > 0 && line[0] == '<' {
			count++
		}
	}
	assert.Equal(t, 1, count, "only one tasks-link marker should exist")
}

// TestUpsertTasksLink_ReplacesExisting verifies UpsertTasksLink replaces the existing
// marker so only one marker remains.
func TestUpsertTasksLink_ReplacesExisting(t *testing.T) {
	body := "# Title\n\nContent.\n<!-- symphony:tasks-link comment_id=11 generated_at=2026-01-01T00:00:00Z model=sonnet -->"
	ts := time.Date(2026, 5, 18, 10, 0, 0, 0, time.UTC)
	result := UpsertTasksLink(body, 22, ts, "opus")

	// Old marker replaced.
	assert.NotContains(t, result, "comment_id=11")
	assert.Contains(t, result, "comment_id=22")

	// Exactly one marker.
	markerCount := countSubstring(result, "symphony:tasks-link")
	assert.Equal(t, 1, markerCount, "exactly one tasks-link marker must remain after upsert")
}

// TestUpsertSyncCheckpoint_AppendsWhenAbsent verifies the marker is appended correctly.
func TestUpsertSyncCheckpoint_AppendsWhenAbsent(t *testing.T) {
	body := "# Title\n\nContent."
	ts := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	result := UpsertSyncCheckpoint(body, ts)
	assert.Contains(t, result, "<!-- symphony:sync-checkpoint ts=2026-05-18T12:00:00Z -->")
	assert.Equal(t, 1, countSubstring(result, "symphony:sync-checkpoint"), "only one checkpoint marker")
}

// TestUpsertSyncCheckpoint_ReplacesExisting verifies upsert replaces the old marker.
func TestUpsertSyncCheckpoint_ReplacesExisting(t *testing.T) {
	body := "# Title\n\nContent.\n<!-- symphony:sync-checkpoint ts=2026-01-01T00:00:00Z -->"
	ts := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	result := UpsertSyncCheckpoint(body, ts)
	assert.NotContains(t, result, "2026-01-01")
	assert.Contains(t, result, "2026-05-18")
	assert.Equal(t, 1, countSubstring(result, "symphony:sync-checkpoint"))
}

// TestParseSyncCheckpoint verifies the timestamp is extracted correctly.
func TestParseSyncCheckpoint(t *testing.T) {
	body := "# Body\n\n<!-- symphony:sync-checkpoint ts=2026-05-18T10:30:00Z -->"
	ts, ok := ParseSyncCheckpoint(body)
	require.True(t, ok)
	assert.Equal(t, 2026, ts.Year())
	assert.Equal(t, time.May, ts.Month())
	assert.Equal(t, 18, ts.Day())
}

// TestParseSyncCheckpoint_NotFound returns false for bodies without the marker.
func TestParseSyncCheckpoint_NotFound(t *testing.T) {
	_, ok := ParseSyncCheckpoint("no marker here")
	assert.False(t, ok)
}

// helpers

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func countSubstring(s, sub string) int {
	count := 0
	idx := 0
	for {
		i := indexOf(s[idx:], sub)
		if i < 0 {
			break
		}
		count++
		idx += i + len(sub)
	}
	return count
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
