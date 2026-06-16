package bot

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestQuotaModeFromStatus(t *testing.T) {
	cases := []struct {
		name      string
		statusID  string
		wantMode  QuotaMode
		wantError bool
	}{
		{"empty falls back to QA", "", QuotaModeQA, false},
		{"Commands maps to QA", config.StatusCommands, QuotaModeQA, false},
		{"Backlog maps to IssueOps", config.StatusBacklog, QuotaModeIssueOps, false},
		{"InReview maps to PROps", config.StatusInReview, QuotaModePROps, false},
		// #716: Discussion was merged into Backlog; the old ID must now be rejected.
		{"old Discussion ID is unsupported", "4cc7ec45", "", true},
		{"unknown ID is unsupported", "deadbeef", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode, err := quotaModeFromStatus(tc.statusID)
			if tc.wantError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "unsupported status option id")
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.wantMode, mode)
			}
		})
	}
}
