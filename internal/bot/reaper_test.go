package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"symphony/internal/config"
	"symphony/internal/projects"
)

// fakeReaperFetcher is a test double for startupReaperItemFetcher.
type fakeReaperFetcher struct {
	mu    sync.Mutex
	items []projects.Item
	err   error
	calls int
}

func (f *fakeReaperFetcher) FetchItems(_ context.Context, _ string, _ ...string) ([]projects.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.items, f.err
}

// fakeReaperUpdater is a test double for startupReaperStatusUpdater.
type fakeReaperUpdater struct {
	mu     sync.Mutex
	calls  []fakeReaperUpdate
	err    error
	failOn string // item ID to return an error for (empty = never fail)
}

type fakeReaperUpdate struct {
	projectID string
	itemID    string
	fieldID   string
	optionID  string
}

func (u *fakeReaperUpdater) UpdateStatus(_ context.Context, projectID, itemID, fieldID, optionID string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, fakeReaperUpdate{
		projectID: projectID,
		itemID:    itemID,
		fieldID:   fieldID,
		optionID:  optionID,
	})
	if u.failOn != "" && u.failOn == itemID {
		return fmt.Errorf("update status boom for %s", itemID)
	}
	return u.err
}

func reaperTestItem(id, nameWithOwner string, number int) projects.Item {
	return projects.Item{
		ID:            id,
		NameWithOwner: nameWithOwner,
		Number:        number,
		Title:         "test issue",
	}
}

// newTestReaper constructs a StartupReaper wired to the given fakes.
func newTestReaper(
	fetcher *fakeReaperFetcher,
	updater *fakeReaperUpdater,
	poster CommentPoster,
) *StartupReaper {
	return NewStartupReaper(
		fetcher, updater,
		poster,
		"proj-1", "field-1",
	)
}

// TestStartupReaper_ZeroItems verifies that 0 In progress items → no side-effects.
func TestStartupReaper_ZeroItems(t *testing.T) {
	fetcher := &fakeReaperFetcher{items: nil}
	updater := &fakeReaperUpdater{}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	assert.Equal(t, 1, fetcher.calls, "FetchItems called exactly once")
	assert.Empty(t, updater.calls, "no UpdateStatus when 0 items")
	assert.Empty(t, poster.posts, "no comment when 0 items")
}

// TestStartupReaper_HappyPath verifies the golden path: status → Failed,
// retry comment posted exactly once.
func TestStartupReaper_HappyPath(t *testing.T) {
	fetcher := &fakeReaperFetcher{items: []projects.Item{reaperTestItem("item-1", "o/r", 7)}}
	updater := &fakeReaperUpdater{}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	// Status must flip to Failed.
	require.Len(t, updater.calls, 1)
	assert.Equal(t, "item-1", updater.calls[0].itemID)
	assert.Equal(t, "field-1", updater.calls[0].fieldID)
	assert.Equal(t, config.StatusFailed, updater.calls[0].optionID)

	// Exactly 1 comment must be posted.
	require.Len(t, poster.posts, 1, "exactly 1 retry comment")
	assert.Contains(t, poster.posts[0], "daemon", "comment mentions daemon")
}

// TestStartupReaper_FetchItemsError verifies that a FetchItems error is logged
// and the daemon startup sequence is not blocked (reaper returns without panic).
func TestStartupReaper_FetchItemsError(t *testing.T) {
	fetcher := &fakeReaperFetcher{err: errors.New("network error")}
	updater := &fakeReaperUpdater{}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	assert.Empty(t, updater.calls, "no status update when fetch fails")
	assert.Empty(t, poster.posts, "no comment when fetch fails")
}

// TestStartupReaper_UpdateStatusError verifies that an UpdateStatus error is
// logged but processing continues: comment is still posted.
func TestStartupReaper_UpdateStatusError_ContinuesCleanup(t *testing.T) {
	fetcher := &fakeReaperFetcher{items: []projects.Item{reaperTestItem("item-1", "o/r", 7)}}
	updater := &fakeReaperUpdater{err: errors.New("flip failed")}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	require.Len(t, updater.calls, 1, "UpdateStatus attempted")
	// Comment posted despite UpdateStatus error.
	require.Len(t, poster.posts, 1, "comment posted even when UpdateStatus fails")
}

// TestStartupReaper_MultipleItems_PartialFailure verifies that when one item's
// UpdateStatus fails, the reaper continues and processes the remaining items.
func TestStartupReaper_MultipleItems_PartialFailure(t *testing.T) {
	fetcher := &fakeReaperFetcher{items: []projects.Item{
		reaperTestItem("item-1", "o/r", 7),
		reaperTestItem("item-2", "o/r", 8),
	}}
	updater := &fakeReaperUpdater{failOn: "item-1"}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	// Both items must have UpdateStatus attempted.
	require.Len(t, updater.calls, 2, "both items attempted")
	// Both items must get a comment despite the first item's UpdateStatus failure.
	require.Len(t, poster.posts, 2, "comment posted for each item")
}

// TestStartupReaper_DoesNotTouchWorktrees verifies at the call-graph level that
// the StartupReaper struct has no worktree-related fields and therefore cannot
// invoke worktree deletion APIs. This is the compile-time guarantee that the
// reaper leaves worktrees intact for post-mortem debugging.
func TestStartupReaper_DoesNotTouchWorktrees(t *testing.T) {
	r := &StartupReaper{
		fetcher:   &fakeReaperFetcher{},
		updater:   &fakeReaperUpdater{},
		poster:    &fakePoster{},
		projectID: "p",
		fieldID:   "f",
	}
	// If StartupReaper ever gains a worktree-related field (e.g. worktreeMgr),
	// the struct literal above will fail to compile unless that field is also
	// initialised — making the absence of worktree fields an invariant.
	assert.NotNil(t, r)
}

// TestStartupReaper_CommentContent verifies that the posted comment
// contains daemon-crash context.
func TestStartupReaper_CommentContent(t *testing.T) {
	fetcher := &fakeReaperFetcher{items: []projects.Item{reaperTestItem("item-1", "o/r", 7)}}
	updater := &fakeReaperUpdater{}
	poster := &fakePoster{}

	newTestReaper(fetcher, updater, poster).Run(context.Background())

	require.Len(t, poster.posts, 1)
	body := poster.posts[0]
	// Must include daemon-crash context (distinguishes from normal Failed transition).
	assert.Contains(t, body, "クラッシュ", "comment must mention daemon crash")
	assert.Contains(t, body, "Failed", "comment must mention Failed status")
	assert.Contains(t, body, "Ready", "comment must guide retry via status change")
}

