package worktree

import "sync"

// repoLockMap serialises operations per `<owner>/<repo>` so two
// concurrent AddIssueWorktree calls for the same repo do not race the
// initial clone or produce duplicate worktree directories
// (Decision #9 — in-process mutex, sync.Map of *sync.Mutex).
type repoLockMap struct {
	m sync.Map
}

func newRepoLockMap() *repoLockMap {
	return &repoLockMap{}
}

// lock acquires the repo-scoped mutex and returns the unlock func. The
// caller `defer`s the result so the lock releases even on panic.
func (l *repoLockMap) lock(repoKey string) func() {
	v, _ := l.m.LoadOrStore(repoKey, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
