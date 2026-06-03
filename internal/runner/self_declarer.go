package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"symphony/internal/config"
)

// botSelfDeclarer implements SelfDeclareRunner using RunBot (the same bwrap
// sandbox used for Q&A runs). It is the production implementation; tests
// inject a mock via contextFetcher.WithSelfDeclarer.
type botSelfDeclarer struct {
	cfg          *config.Config
	home         string
	logDir       string
	worktreePath string
	tokenSrc     installTokenSource
	// headroom gates ANTHROPIC_BASE_URL injection for the self-declare run
	// (#629); inherited from the flow Runner so task generation routes through
	// headroom on the same terms as the impl run. nil/unhealthy → direct.
	headroom HeadroomProvider
	runFn    func(ctx context.Context, opts BotRunOptions) (BotRunResult, error)
}

func newBotSelfDeclarer(cfg *config.Config, home, logDir, worktreePath string, tokenSrc installTokenSource, headroom HeadroomProvider) *botSelfDeclarer {
	return &botSelfDeclarer{
		cfg:          cfg,
		home:         home,
		logDir:       logDir,
		worktreePath: worktreePath,
		tokenSrc:     tokenSrc,
		headroom:     headroom,
	}
}

// Generate invokes Claude via RunBot in non-streaming mode and returns the
// plain-text response. modelAlias must be "opus" or "sonnet".
func (d *botSelfDeclarer) Generate(ctx context.Context, prompt, modelAlias string) (string, error) {
	installToken, err := d.tokenSrc.InstallationTokenWithMinTTL(ctx, codingInstallTokenMinTTL)
	if err != nil {
		return "", fmt.Errorf("mint token: %w", err)
	}

	workDir := filepath.Join(d.logDir, "self-declare")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir work dir: %w", err)
	}

	claudeProjectsDir := selfDeclareClaudeProjectsDir(d.home, d.worktreePath)
	if err := os.MkdirAll(claudeProjectsDir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir claude projects dir: %w", err)
	}

	sessionID := uuid.NewString()
	ts := time.Now().Unix()
	logPath := filepath.Join(workDir, fmt.Sprintf("self-declare-%d.log", ts))
	// #527: buildBwrapArgs (sandbox.go) rejects an empty EventsLogPath since
	// #201 made it mandatory across every claude spawn path. The file must
	// also exist on disk before bwrap runs so `--bind` can target it.
	eventsLogPath := filepath.Join(workDir, fmt.Sprintf("self-declare-%d-events.jsonl", ts))
	if err := os.WriteFile(eventsLogPath, nil, 0o600); err != nil {
		return "", fmt.Errorf("create events log: %w", err)
	}

	runFn := d.runFn
	if runFn == nil {
		runFn = RunBot
	}

	res, err := runFn(ctx, BotRunOptions{
		Cfg:               d.cfg,
		Home:              d.home,
		WorktreePath:      d.worktreePath,
		ClaudeProjectsDir: claudeProjectsDir,
		SessionID:         sessionID,
		Resume:            false,
		Prompt:            prompt,
		LogPath:           logPath,
		EventsLogPath:     eventsLogPath,
		Timeout:           5 * time.Minute,
		InstallationToken: installToken,
		ModelAlias:        modelAlias,
		DisableEditing:    true,
		HeadroomBaseURL:   HeadroomBaseURL(d.headroom),
	})
	if err != nil {
		return "", fmt.Errorf("claude run failed: %w", err)
	}
	return res.Reply, nil
}

// selfDeclareClaudeProjectsDir mirrors bot.ClaudeProjectsDir without importing
// the bot package (import cycle: bot already imports runner). Both '/' and '.'
// are replaced so the encoded path matches what the claude CLI derives from $CWD.
func selfDeclareClaudeProjectsDir(home, worktreePath string) string {
	encoded := strings.ReplaceAll(strings.ReplaceAll(worktreePath, "/", "-"), ".", "-")
	return filepath.Join(home, ".claude", "projects", encoded)
}
