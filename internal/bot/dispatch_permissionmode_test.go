package bot

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
)

// fakePermissionModeResolver records Resolve calls and returns a
// caller-controlled string for dispatcher tests.
type fakePermissionModeResolver struct {
	mu      sync.Mutex
	calls   []ThreadKey
	results map[ThreadKey]string
}

func (f *fakePermissionModeResolver) Resolve(_ context.Context, t ThreadKey) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t)
	return f.results[t]
}

// permissionModeEvent builds a basic Backlog MentionEvent for a given issue.
func permissionModeEvent(issueNumber int) MentionEvent {
	return MentionEvent{
		Thread:             ThreadKey{NameWithOwner: "owner/repo", Number: issueNumber},
		CommentID:          800,
		AuthorLogin:        "alice",
		Body:               "@symphony\nplease implement",
		ItemStatusOptionID: config.StatusBacklog,
		ProjectItemID:      "PVTI_pm",
	}
}

// TestDispatch_PermissionMode_AutoLabel verifies that when the resolver
// returns "auto" the BotRunInput carries PermissionMode="auto".
func TestDispatch_PermissionMode_AutoLabel(t *testing.T) {
	const issueNumber = 55

	sess := &fakeSessionResolver{id: "uuid-pm-auto"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pm"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	resolver := &fakePermissionModeResolver{
		results: map[ThreadKey]string{
			{NameWithOwner: "owner/repo", Number: issueNumber}: PermissionModeAuto,
		},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:               sess,
		Worktrees:              wt,
		Runner:                 run,
		Poster:                 poster,
		PermissionModeResolver: resolver,
	})
	require.NoError(t, d.Handle(context.Background(), permissionModeEvent(issueNumber)))

	require.Len(t, run.inputs, 1, "runner must have received one call")
	assert.Equal(t, PermissionModeAuto, run.inputs[0].PermissionMode,
		"BotRunInput.PermissionMode must be auto when label is set")
}

// TestDispatch_PermissionMode_NoLabel verifies that without the label the
// BotRunInput carries PermissionMode="" (bypassPermissions default).
func TestDispatch_PermissionMode_NoLabel(t *testing.T) {
	const issueNumber = 56

	sess := &fakeSessionResolver{id: "uuid-pm-bypass"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pm-bypass"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	resolver := &fakePermissionModeResolver{
		results: map[ThreadKey]string{}, // no match → ""
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:               sess,
		Worktrees:              wt,
		Runner:                 run,
		Poster:                 poster,
		PermissionModeResolver: resolver,
	})
	require.NoError(t, d.Handle(context.Background(), permissionModeEvent(issueNumber)))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "", run.inputs[0].PermissionMode,
		"BotRunInput.PermissionMode must be empty when label is absent")
}

// TestDispatch_PermissionMode_KillSwitch verifies that SYMPHONY_AUTO_MODE_DISABLED=1
// forces "" even when the resolver would return "auto".
func TestDispatch_PermissionMode_KillSwitch(t *testing.T) {
	t.Setenv("SYMPHONY_AUTO_MODE_DISABLED", "1")

	const issueNumber = 57

	sess := &fakeSessionResolver{id: "uuid-pm-kill"}
	wt := &fakeWorktreeResolver{path: "/tmp/wt-pm-kill"}
	run := &fakeRunner{out: BotRunOutput{Reply: "ok"}}
	poster := &fakePoster{}

	resolver := &fakePermissionModeResolver{
		results: map[ThreadKey]string{
			{NameWithOwner: "owner/repo", Number: issueNumber}: PermissionModeAuto,
		},
	}

	d := NewDispatcher(DispatcherDeps{
		Sessions:               sess,
		Worktrees:              wt,
		Runner:                 run,
		Poster:                 poster,
		PermissionModeResolver: resolver,
	})
	require.NoError(t, d.Handle(context.Background(), permissionModeEvent(issueNumber)))

	require.Len(t, run.inputs, 1)
	assert.Equal(t, "", run.inputs[0].PermissionMode,
		"kill-switch must force bypassPermissions regardless of label")
}
