package symphony

import (
	"sync"

	"symphony/internal/projects"
)

// State tracks which items are currently in-progress.
// GitHub is the source of truth; this is a local cache to avoid duplicate dispatch.
type State struct {
	mu         sync.Mutex
	inProgress map[string]projects.Item // key: item ID
}

func NewState() *State {
	return &State{inProgress: make(map[string]projects.Item)}
}

// TryAcquire marks an item as in-progress if it is not already tracked.
// Returns true when the item was newly acquired.
func (s *State) TryAcquire(item projects.Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.inProgress[item.ID]; exists {
		return false
	}
	s.inProgress[item.ID] = item
	return true
}

// Release removes an item from the in-progress set.
func (s *State) Release(itemID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inProgress, itemID)
}

// InProgress returns a snapshot of all currently tracked items.
func (s *State) InProgress() []projects.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]projects.Item, 0, len(s.inProgress))
	for _, item := range s.inProgress {
		items = append(items, item)
	}
	return items
}

// Len returns the number of in-progress items.
func (s *State) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inProgress)
}
