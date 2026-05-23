package worktree

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type worktreeMeta struct {
	CreatedBy string `json:"created_by"`
}

// WriteWorktreeMeta writes .symphony-meta.json into the worktree directory,
// recording how the worktree was created. createdBy is "daemon" when the bot
// created it automatically and "manual" when the user added it via the web UI.
func WriteWorktreeMeta(path, createdBy string) error {
	data, err := json.Marshal(worktreeMeta{CreatedBy: createdBy})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, ".symphony-meta.json"), data, 0o644)
}

// ReadWorktreeMeta returns the created_by value from .symphony-meta.json.
// Returns "" when the file is absent or unparseable — callers treat "" as
// "unknown origin".
func ReadWorktreeMeta(path string) string {
	data, err := os.ReadFile(filepath.Join(path, ".symphony-meta.json"))
	if err != nil {
		return ""
	}
	var m worktreeMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return ""
	}
	return m.CreatedBy
}
