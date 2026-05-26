package eventlog

import (
	"context"
	"fmt"
)

// WorktreeSnapshotRecord is the on-disk jsonl shape for one worktree
// snapshot tick. Field names match the keys produced by
// internal/bot/snapshotter.go's pre-#382 single-file writer so existing
// `jq` queries documented in issue #154's tasks comment keep working
// unchanged.
type WorktreeSnapshotRecord struct {
	TS                  string   `json:"ts"`
	Event               string   `json:"event"`
	Repo                string   `json:"repo"`
	Metadata            []string `json:"metadata"`
	WorkingDirs         []string `json:"working_dirs"`
	DeltaAddedMeta      []string `json:"delta_added_metadata"`
	DeltaRemovedMeta    []string `json:"delta_removed_metadata"`
	DeltaAddedWorking   []string `json:"delta_added_working"`
	DeltaRemovedWorking []string `json:"delta_removed_working"`
}

// AppendWorktreeSnapshot writes one snapshot record to the
// worktree-snapshots category. The record is written verbatim so
// `TS` must already carry the desired RFC3339Nano timestamp — the
// snapshotter stamps it consistently across all repos in a single
// tick.
func (l *Log) AppendWorktreeSnapshot(ctx context.Context, r WorktreeSnapshotRecord) error {
	if l == nil {
		return nil
	}
	_ = ctx
	if r.TS == "" {
		return fmt.Errorf("eventlog: worktree-snapshot: ts is required")
	}
	return l.appendWorktree(r)
}
