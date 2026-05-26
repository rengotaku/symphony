package eventlog

import (
	"errors"
	"fmt"
	"sync"

	"symphony/internal/persistlog"
)

// Log is the daemon-owned handle for the jsonl event streams. One Log
// holds three independent persistlog writers — sys-events, bot-events
// (one sub-writer per thread_key) and worktree-snapshots — and is safe
// for concurrent Append from many goroutines.
//
// A nil *Log is treated as a no-op everywhere so unit tests and code
// paths that run before the daemon wires the log can call methods
// without nil-checks.
type Log struct {
	root string

	sysWriter      *persistlog.Writer
	worktreeWriter *persistlog.Writer

	mu         sync.Mutex
	botWriters map[string]*persistlog.Writer // keyed by sanitized thread_key
	opts       []persistlog.Option
}

// NewLog wires a Log against the given root directory (typically
// LogsRoot(home)). Sys-events and worktree-snapshots writers are created
// up front; bot_events writers are created lazily per thread on first
// Append so the daemon does not open one fd per known thread at startup
// (a heavy-bot deployment has hundreds of threads but only a few hot).
//
// opts is passed through to every underlying persistlog.Writer so tests
// can inject WithClock() once and pin every category to the same fake
// time.
func NewLog(root string, opts ...persistlog.Option) (*Log, error) {
	if root == "" {
		return nil, errors.New("eventlog: root is required")
	}
	sysW, err := persistlog.NewWriter(root, CategorySysEvents, "", opts...)
	if err != nil {
		return nil, fmt.Errorf("eventlog: sys-events writer: %w", err)
	}
	wsW, err := persistlog.NewWriter(root, CategoryWorktreeSnapshots, "", opts...)
	if err != nil {
		return nil, fmt.Errorf("eventlog: worktree-snapshots writer: %w", err)
	}
	return &Log{
		root:           root,
		sysWriter:      sysW,
		worktreeWriter: wsW,
		botWriters:     make(map[string]*persistlog.Writer),
		opts:           opts,
	}, nil
}

// Root returns the on-disk root directory backing the Log. Useful for
// housekeeping (which sweeps the whole tree) and for the migration
// helpers in this package.
func (l *Log) Root() string {
	if l == nil {
		return ""
	}
	return l.root
}

// Close flushes and releases every writer. Best-effort: returns the
// first error encountered while still attempting to close the rest.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	var firstErr error
	if err := l.sysWriter.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := l.worktreeWriter.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	l.mu.Lock()
	writers := make([]*persistlog.Writer, 0, len(l.botWriters))
	for k, w := range l.botWriters {
		writers = append(writers, w)
		delete(l.botWriters, k)
	}
	l.mu.Unlock()
	for _, w := range writers {
		if err := w.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// botWriterFor returns (creating on first use) the persistlog writer for
// the given sanitized thread_key. Caller already passed a sanitized key
// — the eventlog API only exposes sanitized writes.
func (l *Log) botWriterFor(subKey string) (*persistlog.Writer, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w, ok := l.botWriters[subKey]; ok {
		return w, nil
	}
	w, err := persistlog.NewWriter(l.root, CategoryBotEvents, subKey, l.opts...)
	if err != nil {
		return nil, fmt.Errorf("eventlog: bot-events writer for %q: %w", subKey, err)
	}
	l.botWriters[subKey] = w
	return w, nil
}

// appendSys writes one sys-events record. Errors are returned to the
// caller; sysevent.Recorder turns them into slog.Warn so the body op
// continues (#169 decision (7)).
func (l *Log) appendSys(record any) error {
	if l == nil {
		return nil
	}
	if err := l.sysWriter.Append(record); err != nil {
		return fmt.Errorf("eventlog: sys-events append: %w", err)
	}
	return nil
}

// appendBot writes one bot-events record under the sanitized thread_key.
func (l *Log) appendBot(subKey string, record any) error {
	if l == nil {
		return nil
	}
	w, err := l.botWriterFor(subKey)
	if err != nil {
		return err
	}
	if err := w.Append(record); err != nil {
		return fmt.Errorf("eventlog: bot-events append (%s): %w", subKey, err)
	}
	return nil
}

// appendWorktree writes one worktree-snapshot record.
func (l *Log) appendWorktree(record any) error {
	if l == nil {
		return nil
	}
	if err := l.worktreeWriter.Append(record); err != nil {
		return fmt.Errorf("eventlog: worktree-snapshots append: %w", err)
	}
	return nil
}

