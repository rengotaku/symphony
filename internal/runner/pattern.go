package runner

import (
	"regexp"

	"symphony/internal/config"
)

// defaultSearchPatterns are regexes matched against Bash commands to detect
// "exploration loops" — Claude searching for tools/paths without making progress.
var defaultSearchPatterns = []string{
	`\bwhich\b`,
	`\bwhereis\b`,
	`\bfind\b`,
	`\blocate\b`,
	`\btype\b`,
	`\bcommand\b`,
}

type toolUseRecord struct {
	name    string
	bashCmd string
}

// patternDetection describes newly-triggered pattern detections after a record() call.
// Fields are true only on the rising edge (first time the pattern fires); subsequent
// calls that keep the pattern active return false so log output stays quiet.
type patternDetection struct {
	ExploreLoop  bool // Bash search-pattern commands fill window, no Write/Edit
	NoCodeChange bool // all window entries are Bash, no Write/Edit
}

// patternMonitor tracks a sliding window of tool_use events to detect stuck patterns.
type patternMonitor struct {
	window             []toolUseRecord
	windowSize         int
	minMatch           int
	searchPatterns     []*regexp.Regexp
	exploreLoopActive  bool
	noCodeChangeActive bool
}

func newPatternMonitor(cfg config.RunnerConfig) *patternMonitor {
	patterns := make([]*regexp.Regexp, 0, len(defaultSearchPatterns))
	for _, s := range defaultSearchPatterns {
		if r, err := regexp.Compile(s); err == nil {
			patterns = append(patterns, r)
		}
	}
	return &patternMonitor{
		windowSize:     cfg.PatternExploreWindow,
		minMatch:       cfg.PatternExploreMinMatch,
		searchPatterns: patterns,
	}
}

// record adds a tool_use event to the sliding window and returns newly-triggered detections.
func (pm *patternMonitor) record(toolName, bashCmd string) patternDetection {
	pm.window = append(pm.window, toolUseRecord{name: toolName, bashCmd: bashCmd})
	if len(pm.window) > pm.windowSize {
		pm.window = pm.window[1:]
	}

	exploreLoop := pm.checkExploreLoop()
	noCodeChange := pm.checkNoCodeChange()

	det := patternDetection{
		ExploreLoop:  exploreLoop && !pm.exploreLoopActive,
		NoCodeChange: noCodeChange && !pm.noCodeChangeActive,
	}
	pm.exploreLoopActive = exploreLoop
	pm.noCodeChangeActive = noCodeChange
	return det
}

// checkExploreLoop returns true when the window is full, contains no Write/Edit,
// and has at least minMatch Bash commands matching a search pattern.
func (pm *patternMonitor) checkExploreLoop() bool {
	if len(pm.window) < pm.windowSize {
		return false
	}
	searchCount := 0
	for _, r := range pm.window {
		switch r.name {
		case "Write", "Edit":
			return false
		case "Bash":
			for _, pat := range pm.searchPatterns {
				if pat.MatchString(r.bashCmd) {
					searchCount++
					break
				}
			}
		}
	}
	return searchCount >= pm.minMatch
}

// checkNoCodeChange returns true when the window is full and every entry is a
// Bash call (implying no Write/Edit has occurred in the window).
func (pm *patternMonitor) checkNoCodeChange() bool {
	if len(pm.window) < pm.windowSize {
		return false
	}
	for _, r := range pm.window {
		if r.name != "Bash" {
			return false
		}
	}
	return true
}
