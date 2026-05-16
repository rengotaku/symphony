// Package symphony implements the daemon core and polling loop.
package symphony

import (
	"context"

	"symphony/internal/projects"
	"symphony/internal/runner"
)

// Runner executes the work for a single Project item.
// The concrete implementation (bubblewrap + claude -p) lives in internal/runner.
type Runner interface {
	Run(ctx context.Context, item projects.Item, opts runner.RunOptions) error
}
