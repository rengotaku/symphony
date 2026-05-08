// Package workflow loads and renders WORKFLOW.md prompt templates.
package workflow

import _ "embed"

//go:embed WORKFLOW.md
var workflowContent string

// Load returns the embedded WORKFLOW.md content.
func Load() string {
	return workflowContent
}
