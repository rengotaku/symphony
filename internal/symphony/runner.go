// Package symphony implements the daemon core and polling loop.
package symphony

import (
	"context"

	"symphony/internal/projects"
)

// Runner executes the work for a single Project item.
// The concrete implementation (bubblewrap + claude -p) lives in a separate sub-issue.
type Runner interface {
	Run(ctx context.Context, item projects.Item) error
}
