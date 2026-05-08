package symphony

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"symphony/internal/projects"
)

func item(id string) projects.Item {
	return projects.Item{ID: id, URL: "https://github.com/owner/repo/issues/1", Title: "test"}
}

func TestState_TryAcquire(t *testing.T) {
	s := NewState()

	assert.True(t, s.TryAcquire(item("a")), "first acquire should succeed")
	assert.False(t, s.TryAcquire(item("a")), "second acquire of same item should fail")
	assert.True(t, s.TryAcquire(item("b")), "different item should succeed")
	assert.Equal(t, 2, s.Len())
}

func TestState_Release(t *testing.T) {
	s := NewState()
	s.TryAcquire(item("x"))

	s.Release("x")

	assert.Equal(t, 0, s.Len())
	assert.True(t, s.TryAcquire(item("x")), "re-acquire after release should succeed")
}

func TestState_InProgress(t *testing.T) {
	s := NewState()
	s.TryAcquire(item("a"))
	s.TryAcquire(item("b"))

	snapshot := s.InProgress()

	assert.Len(t, snapshot, 2)
}
