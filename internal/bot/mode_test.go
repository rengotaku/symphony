package bot

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

func TestResolveMode_BacklogMapsToIssueOps(t *testing.T) {
	mode, err := ResolveMode(config.StatusBacklog, config.StatusBacklog, config.StatusInReview)
	require.NoError(t, err)
	assert.Equal(t, ModeIssueOps, mode)
}

func TestResolveMode_InReviewMapsToPROps(t *testing.T) {
	mode, err := ResolveMode(config.StatusInReview, config.StatusBacklog, config.StatusInReview)
	require.NoError(t, err)
	assert.Equal(t, ModePROps, mode)
}

func TestResolveMode_EmptyStatusErrors(t *testing.T) {
	_, err := ResolveMode("", config.StatusBacklog, config.StatusInReview)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

func TestResolveMode_UnsupportedStatusErrors(t *testing.T) {
	_, err := ResolveMode(config.StatusInProgress, config.StatusBacklog, config.StatusInReview)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported")
}

func TestResolveModeFromConfig_UsesPackageDefaults(t *testing.T) {
	mode, err := ResolveModeFromConfig(config.StatusBacklog)
	require.NoError(t, err)
	assert.Equal(t, ModeIssueOps, mode)

	mode, err = ResolveModeFromConfig(config.StatusInReview)
	require.NoError(t, err)
	assert.Equal(t, ModePROps, mode)
}
