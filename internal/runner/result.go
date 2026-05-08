package runner

// Result holds the outcome of a single item execution.
type Result struct {
	ExitCode     int
	WorktreePath string
	LogPath      string
	PRURL        string // empty if no PR was created
}
