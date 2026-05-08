package workflow

import (
	"strings"
)

// TaskType represents the classification of an issue title.
type TaskType string

const (
	TaskTypeFeat TaskType = "feat"
	TaskTypeFix  TaskType = "fix"
	TaskTypeDocs TaskType = "docs"
	// TaskTypeSkip signals that the issue should not be processed (e.g. 議論: prefix).
	TaskTypeSkip TaskType = "skip"
	// TaskTypeDefault handles unknown/no-prefix issues as a general task.
	TaskTypeDefault TaskType = "default"
)

// Classify inspects the issue title and returns the corresponding TaskType.
// Supports both plain prefix ("feat:") and scoped prefix ("feat(scope):").
// Returns TaskTypeSkip for 議論: prefix.
// Returns TaskTypeDefault for unrecognized or absent prefixes.
func Classify(title string) (TaskType, error) {
	switch {
	case strings.HasPrefix(title, "議論:") || strings.HasPrefix(title, "議論："):
		return TaskTypeSkip, nil
	case hasTypePrefix(title, "feat"):
		return TaskTypeFeat, nil
	case hasTypePrefix(title, "fix"):
		return TaskTypeFix, nil
	case hasTypePrefix(title, "docs"):
		return TaskTypeDocs, nil
	default:
		return TaskTypeDefault, nil
	}
}

// hasTypePrefix returns true if title starts with "<t>:" or "<t>(...):" (conventional commit with scope).
func hasTypePrefix(title, t string) bool {
	if strings.HasPrefix(title, t+":") || strings.HasPrefix(title, t+"：") {
		return true
	}
	// scoped form: feat(scope): ...
	rest, ok := strings.CutPrefix(title, t+"(")
	if !ok {
		return false
	}
	_, after, ok := strings.Cut(rest, ")")
	return ok && (strings.HasPrefix(after, ":") || strings.HasPrefix(after, "："))
}
