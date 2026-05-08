package logview

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const pollInterval = 500 * time.Millisecond

type streamEvent struct {
	Type    string         `json:"type"`
	Message *streamMessage `json:"message,omitempty"`
	IsError bool           `json:"is_error"`
	CostUSD *float64       `json:"cost_usd,omitempty"`
	Subtype string         `json:"subtype,omitempty"`
}

type streamMessage struct {
	Content []contentBlock `json:"content"`
}

type contentBlock struct {
	Type  string          `json:"type"`
	Name  string          `json:"name,omitempty"`
	Text  string          `json:"text,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

type toolInput struct {
	Command  string `json:"command"`
	FilePath string `json:"file_path"`
}

// heartbeatLine is the JSON structure written by the runner watchdog on each tick.
type heartbeatLine struct {
	Kind       string `json:"kind"`
	ElapsedMin int    `json:"elapsed_min"`
	Modified   int    `json:"modified"`
	Tools      int    `json:"tools"`
	LastTool   string `json:"last_tool,omitempty"`
	API        int    `json:"api"`
	Phase      string `json:"phase"`
}

// hookEventLine is a single line from the hook events log written by log-event.sh.
type hookEventLine struct {
	Hook string          `json:"hook"`
	Data json.RawMessage `json:"data"`
}

// hookEventData extracts the most useful fields from a hook event's data payload.
type hookEventData struct {
	ToolName string `json:"tool_name"` // PreToolUse / PostToolUse / PostToolUseFailure
	Source   string `json:"source"`    // SessionStart
	Error    string `json:"error"`     // StopFailure
}

// eventsPathFrom returns the companion events.jsonl path for a given main log path.
// Convention: "<id>-<ts>.log" → "<id>-<ts>-events.jsonl".
func eventsPathFrom(logPath string) string {
	return strings.TrimSuffix(logPath, ".log") + "-events.jsonl"
}

// Tail reads the log file and writes the last n formatted (or raw) entries to w.
func Tail(w io.Writer, logPath string, n int, raw bool) error {
	f, err := os.Open(logPath)
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	defer func() { _ = f.Close() }()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}

	if raw {
		if len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		for _, l := range lines {
			_, _ = fmt.Fprintln(w, l)
		}
		return nil
	}

	entries := parseLines(lines)
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	printEntries(w, entries)
	return nil
}

const maxReadErrors = 5

// Follow streams new log content to w, polling every 500ms.
// When ctx is cancelled (e.g. Ctrl+C), it returns cleanly.
// It automatically switches to a newer log file when one appears.
// Returns an error after maxReadErrors consecutive read failures.
func Follow(ctx context.Context, w io.Writer, logPath string, raw bool) error {
	logsDir := filepath.Dir(logPath)
	itemPrefix := ItemPrefixFromPath(logPath)
	currentPath := logPath
	eventsPath := eventsPathFrom(logPath)
	offset := int64(0)
	eventsOffset := int64(0)
	errCount := 0

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			// Check for a newer log file; reset both offsets on switch
			if newer, _ := FindNewerLog(logsDir, itemPrefix, currentPath); newer != "" {
				if _, err := os.Stat(newer); err == nil {
					currentPath = newer
					eventsPath = eventsPathFrom(newer)
					offset = 0
					eventsOffset = 0
					errCount = 0
					_, _ = fmt.Fprintf(w, "\n[new log: %s]\n", filepath.Base(newer))
				}
			}

			// Main log
			newContent, newOffset, err := readFrom(currentPath, offset)
			if err != nil {
				errCount++
				if errCount >= maxReadErrors {
					return fmt.Errorf("read log %s: %w", filepath.Base(currentPath), err)
				}
				continue
			}
			errCount = 0
			if len(newContent) > 0 {
				offset = newOffset
				newLines := splitLines(newContent)
				if raw {
					for _, l := range newLines {
						if l != "" {
							_, _ = fmt.Fprintln(w, l)
						}
					}
				} else {
					printEntries(w, parseLines(newLines))
				}
			}

			// Hook events log (best-effort; ignore errors since file may not exist yet)
			if evContent, evOffset, evErr := readFrom(eventsPath, eventsOffset); evErr == nil && len(evContent) > 0 {
				eventsOffset = evOffset
				if raw {
					for _, l := range splitLines(evContent) {
						if l != "" {
							_, _ = fmt.Fprintln(w, l)
						}
					}
				} else {
					printEntries(w, parseEventLines(splitLines(evContent)))
				}
			}
		}
	}
}

// readFrom opens path, seeks to offset, reads all remaining content, and returns
// the new content and updated offset.
func readFrom(path string, offset int64) (data []byte, newOffset int64, err error) {
	var f *os.File
	f, err = os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer func() { _ = f.Close() }()

	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	data, err = io.ReadAll(f)
	if err != nil {
		return nil, offset, err
	}
	return data, offset + int64(len(data)), nil
}

func splitLines(data []byte) []string {
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// entry is a single displayable log entry.
type entry struct {
	kind    string
	content string
}

func parseLines(lines []string) []entry {
	var entries []entry
	for _, line := range lines {
		if line == "" {
			continue
		}

		// Plain-text symphony lines
		if strings.HasPrefix(line, "[heartbeat]") ||
			strings.HasPrefix(line, "[rate_limit]") ||
			strings.HasPrefix(line, "[pattern]") {
			kind := extractBracketKind(line)
			// strip the leading "[kind] " prefix from the content
			content := strings.TrimPrefix(line, "["+kind+"] ")
			entries = append(entries, entry{kind: kind, content: content})
			continue
		}

		// JSON lines (heartbeat or claude stream events)
		if !strings.HasPrefix(line, "{") {
			continue
		}

		// Try heartbeat first (emitted by runner watchdog since PR-C).
		var hb heartbeatLine
		if json.Unmarshal([]byte(line), &hb) == nil && hb.Kind == "heartbeat" {
			content := fmt.Sprintf("T+%dm  modified=%d  tools=%d  api=%d  phase=%s",
				hb.ElapsedMin, hb.Modified, hb.Tools, hb.API, hb.Phase)
			if hb.LastTool != "" {
				content += "  last=" + hb.LastTool
			}
			entries = append(entries, entry{kind: "heartbeat", content: content})
			continue
		}

		var ev streamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "assistant":
			if ev.Message == nil {
				continue
			}
			for _, block := range ev.Message.Content {
				switch block.Type {
				case "text":
					text := strings.TrimSpace(block.Text)
					if text == "" {
						continue
					}
					if runes := []rune(text); len(runes) > 100 {
						text = string(runes[:100]) + "…"
					}
					entries = append(entries, entry{kind: "text", content: text})
				case "tool_use":
					arg := parseToolArg(block.Name, block.Input)
					entries = append(entries, entry{kind: "tool_use", content: block.Name + "  " + arg})
				}
			}
		case "result":
			if ev.CostUSD != nil {
				entries = append(entries, entry{
					kind:    "result",
					content: fmt.Sprintf("subtype=%s is_error=%v cost=$%.4f", ev.Subtype, ev.IsError, *ev.CostUSD),
				})
			} else {
				entries = append(entries, entry{
					kind:    "result",
					content: fmt.Sprintf("subtype=%s is_error=%v", ev.Subtype, ev.IsError),
				})
			}
		}
	}
	return entries
}

func printEntries(w io.Writer, entries []entry) {
	for _, e := range entries {
		_, _ = fmt.Fprintf(w, "%-12s %s\n", "["+e.kind+"]", e.content)
	}
}

// parseEventLines parses lines from a hook events.jsonl file into displayable entries.
func parseEventLines(lines []string) []entry {
	var entries []entry
	for _, line := range lines {
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var ev hookEventLine
		if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Hook == "" {
			continue
		}
		var d hookEventData
		_ = json.Unmarshal(ev.Data, &d)

		content := ev.Hook
		switch ev.Hook {
		case "PreToolUse", "PostToolUse", "PostToolUseFailure":
			if d.ToolName != "" {
				content += "  " + d.ToolName
			}
		case "SessionStart":
			if d.Source != "" {
				content += "  source=" + d.Source
			}
		case "StopFailure":
			if d.Error != "" {
				if len(d.Error) > 60 {
					d.Error = d.Error[:60] + "…"
				}
				content += "  " + d.Error
			}
		}
		entries = append(entries, entry{kind: "hook", content: content})
	}
	return entries
}

func extractBracketKind(line string) string {
	end := strings.Index(line, "]")
	if end < 0 {
		return "other"
	}
	return line[1:end]
}

func parseToolArg(name string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var inp toolInput
	if err := json.Unmarshal(raw, &inp); err != nil {
		return ""
	}
	switch name {
	case "Bash":
		cmd := inp.Command
		if len(cmd) > 80 {
			cmd = cmd[:80] + "…"
		}
		return cmd
	case "Read", "Write", "Edit":
		return inp.FilePath
	default:
		return ""
	}
}
