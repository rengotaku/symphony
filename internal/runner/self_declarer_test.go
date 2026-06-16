package runner

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// TestBotSelfDeclarer_PassesEventsLogPathToRunBot locks in the #527 contract:
// botSelfDeclarer.Generate must populate BotRunOptions.EventsLogPath and
// pre-create the file on disk. Otherwise buildBwrapArgs rejects the run with
// ErrEventsLogPathRequired (#201) and every self-declare issue dies before
// claude even starts.
func TestBotSelfDeclarer_PassesEventsLogPathToRunBot(t *testing.T) {
	tmp := t.TempDir()
	var captured BotRunOptions
	d := &botSelfDeclarer{
		cfg:          &config.Config{},
		home:         tmp,
		logDir:       tmp,
		worktreePath: tmp + "/wt",
		tokenSrc:     stubTokenSrc{tok: "ghs_test"},
		runFn: func(_ context.Context, opts BotRunOptions) (BotRunResult, error) {
			captured = opts
			return BotRunResult{Reply: "- [ ] task"}, nil
		},
	}

	_, err := d.Generate(context.Background(), "prompt", "sonnet")
	require.NoError(t, err)

	assert.NotEmpty(t, captured.EventsLogPath,
		"BotRunOptions.EventsLogPath must be set so buildBwrapArgs does not reject the run (#201)")

	_, statErr := os.Stat(captured.EventsLogPath)
	assert.NoError(t, statErr,
		"EventsLogPath must exist on disk before RunBot so bwrap --bind can target it")
}
