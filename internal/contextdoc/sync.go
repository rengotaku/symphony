package contextdoc

import (
	"context"
	"fmt"
)

// SyncResult reports which files were written by SyncFromGitHub. Used by the
// caller to log/observe how much work the initial generation did without
// rebuilding the directory listing.
type SyncResult struct {
	Dir           string // absolute host path of the context directory
	TopLevel      Issue  // resolved top-level parent
	WroteIndex    bool   // true when _index.md was (re)written
	WroteSubIssue []int  // issue numbers whose <number>.md was (re)written
}

// SyncFromGitHub resolves the top-level parent of (owner, repo, startNumber),
// fetches every descendant, and writes the context directory on disk. When
// `force` is false the function is a no-op if `_index.md` already exists for
// the resolved top-level parent — the caller is expected to rely on a future
// incremental updater (sub-issue close hook) for subsequent refreshes.
//
// This is the first_thing initial-generation fallback described in #261's
// 検討事項 #4: when the context doc does not yet exist, generate it from the
// GitHub API; further updates happen incrementally.
func SyncFromGitHub(ctx context.Context, doer HTTPDoer, home, owner, repo string, startNumber int, force bool) (*SyncResult, error) {
	tree, err := FetchTree(ctx, doer, owner, repo, startNumber)
	if err != nil {
		return nil, fmt.Errorf("contextdoc: fetch tree: %w", err)
	}
	parent := tree.TopLevel

	if !force && IndexExists(home, parent.Owner, parent.Repo, parent.Number) {
		return &SyncResult{
			Dir:      Dir(home, parent.Owner, parent.Repo, parent.Number),
			TopLevel: parent,
		}, nil
	}

	if err := WriteIndex(home, parent.Owner, parent.Repo, parent.Number, BuildIndexMarkdown(tree)); err != nil {
		return nil, fmt.Errorf("contextdoc: write index: %w", err)
	}
	res := &SyncResult{
		Dir:        Dir(home, parent.Owner, parent.Repo, parent.Number),
		TopLevel:   parent,
		WroteIndex: true,
	}
	for _, sub := range tree.Children {
		if err := WriteSubIssue(home, parent.Owner, parent.Repo, parent.Number, sub.Number, BuildSubIssueMarkdown(sub)); err != nil {
			return nil, fmt.Errorf("contextdoc: write sub #%d: %w", sub.Number, err)
		}
		res.WroteSubIssue = append(res.WroteSubIssue, sub.Number)
	}
	return res, nil
}
