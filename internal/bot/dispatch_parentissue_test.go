package bot

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/runner/pool"
)

// fakeParentIssueChecker records IsParentIssue calls and returns a
// caller-controlled boolean so dispatcher tests can exercise the #503
// parent-issue detection branch without standing up a real HTTP server.
type fakeParentIssueChecker struct {
	mu      sync.Mutex
	calls   []ThreadKey
	matches map[ThreadKey]bool
}

func (f *fakeParentIssueChecker) IsParentIssue(_ context.Context, t ThreadKey) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t)
	return f.matches[t]
}

// parentIssueEvent builds a MentionEvent on a Backlog issue (the typical
// mode for parent-issue @s mentions).
func parentIssueEvent(issueNumber int) MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: issueNumber},
		CommentID:          600,
		AuthorLogin:        "alice",
		Body:               "@symphony\nplease implement this feature",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_parent",
	}
}

// TestDispatch_ParentIssue_PoolPath_FooterApplied verifies that when a thread
// is classified as a parent issue the no-direct-implementation footer is
// appended to the pool prompt so the long-lived pool process cannot produce
// implementation without restarting.
func TestDispatch_ParentIssue_PoolPath_FooterApplied(t *testing.T) {
	const parentNumber = 42

	sess := &fakeSessionResolver{id: "uuid-pi-pool"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pi"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		res: pool.Result{AssistantText: "ok"},
		src: pool.DispatchSourcePool,
	}

	checker := &fakeParentIssueChecker{
		matches: map[ThreadKey]bool{{NameWithOwner: "owner/repo", Number: parentNumber}: true},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:           sess,
		Worktrees:          wt,
		Runner:             run,
		Poster:             poster,
		Pool:               fpd,
		ParentIssueChecker: checker,
	})
	require.NoError(t, d.Handle(context.Background(), parentIssueEvent(parentNumber)))

	require.Len(t, fpd.calls, 1, "pool must have received one dispatch call")
	assert.True(t, strings.Contains(fpd.calls[0].Prompt, "親 issue"),
		"pool prompt must contain parent-issue footer")
}

// TestDispatch_ParentIssue_FallbackPath_DisableEditingParentIssue verifies
// that when the pool fallback fires for a parent-issue thread,
// BotRunInput.DisableEditingParentIssue is true so RunBot passes
// parentIssueDisallowedTools to claude.
func TestDispatch_ParentIssue_FallbackPath_DisableEditingParentIssue(t *testing.T) {
	const parentNumber = 42

	sess := &fakeSessionResolver{id: "uuid-pi-fb"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pi-fb"}
	run := &fakeRunner{out: BotRunOutput{Reply: "fb"}}
	poster := &fakePoster{}
	fpd := &fakePoolDispatcher{
		invokeFallback: true,
		src:            pool.DispatchSourceFallback,
	}

	checker := &fakeParentIssueChecker{
		matches: map[ThreadKey]bool{{NameWithOwner: "owner/repo", Number: parentNumber}: true},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:           sess,
		Worktrees:          wt,
		Runner:             run,
		Poster:             poster,
		Pool:               fpd,
		ParentIssueChecker: checker,
	})
	require.NoError(t, d.Handle(context.Background(), parentIssueEvent(parentNumber)))

	require.Equal(t, int32(1), fpd.fallbackCount.Load(), "fallback must fire")
	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].DisableEditingParentIssue,
		"parent-issue must route fallback into discussion-only mode")
	assert.True(t, strings.Contains(run.inputs[0].Prompt, "親 issue"),
		"fallback prompt must contain parent-issue footer")
}

// TestDispatch_ParentIssue_NonPoolPath_DisableEditingParentIssue verifies
// that the non-pool path (e.g. explicit model alias like @s:opus, or no pool
// configured) also applies DisableEditingParentIssue and the footer for parent
// issues.
func TestDispatch_ParentIssue_NonPoolPath_DisableEditingParentIssue(t *testing.T) {
	const parentNumber = 42

	sess := &fakeSessionResolver{id: "uuid-pi-npool"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pi-npool"}
	run := &fakeRunner{out: BotRunOutput{Reply: "pong"}}
	poster := &fakePoster{}

	checker := &fakeParentIssueChecker{
		matches: map[ThreadKey]bool{{NameWithOwner: "owner/repo", Number: parentNumber}: true},
	}

	// No Pool set → dispatcher uses the non-pool Handle path.
	d := NewDispatcher(DispatcherDeps{
		Sessions:           sess,
		Worktrees:          wt,
		Runner:             run,
		Poster:             poster,
		ParentIssueChecker: checker,
	})
	require.NoError(t, d.Handle(context.Background(), parentIssueEvent(parentNumber)))

	require.Len(t, run.inputs, 1)
	assert.True(t, run.inputs[0].DisableEditingParentIssue,
		"non-pool path must set DisableEditingParentIssue for parent issues")
	assert.True(t, strings.Contains(run.inputs[0].Prompt, "親 issue"),
		"non-pool path prompt must contain parent-issue footer")
}

// TestDispatch_NormalIssue_NoParentIssueRestrictions is a regression guard:
// an ordinary (non-parent) issue must not have DisableEditingParentIssue set
// or the parent-issue footer appended even when a ParentIssueChecker is wired.
func TestDispatch_NormalIssue_NoParentIssueRestrictions(t *testing.T) {
	const normalNumber = 99

	sess := &fakeSessionResolver{id: "uuid-normal"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-normal"}
	run := &fakeRunner{out: BotRunOutput{Reply: "pong"}}
	poster := &fakePoster{}

	checker := &fakeParentIssueChecker{
		matches: map[ThreadKey]bool{}, // number 99 not in matches
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:           sess,
		Worktrees:          wt,
		Runner:             run,
		Poster:             poster,
		ParentIssueChecker: checker,
	})
	ev := parentIssueEvent(normalNumber)
	require.NoError(t, d.Handle(context.Background(), ev))

	require.Len(t, run.inputs, 1)
	assert.False(t, run.inputs[0].DisableEditingParentIssue,
		"normal issue must not have DisableEditingParentIssue set")
	assert.False(t, strings.Contains(run.inputs[0].Prompt, "親 issue"),
		"normal issue prompt must not contain the parent-issue footer")
}

// TestDispatch_ParentIssue_NilChecker_NoEffect verifies that when no
// ParentIssueChecker is configured, a parent-issue mention is treated as a
// normal mention (no footer, no DisableEditingParentIssue). This preserves
// backward-compatibility for deployments that have not yet wired the checker.
func TestDispatch_ParentIssue_NilChecker_NoEffect(t *testing.T) {
	sess := &fakeSessionResolver{id: "uuid-nil-checker"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-nil"}
	run := &fakeRunner{out: BotRunOutput{Reply: "pong"}}
	poster := &fakePoster{}

	// No ParentIssueChecker set.
	d := NewDispatcher(DispatcherDeps{
		Sessions:  sess,
		Worktrees: wt,
		Runner:    run,
		Poster:    poster,
	})
	require.NoError(t, d.Handle(context.Background(), parentIssueEvent(42)))

	require.Len(t, run.inputs, 1)
	assert.False(t, run.inputs[0].DisableEditingParentIssue)
}
