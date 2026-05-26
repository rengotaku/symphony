package eventlog

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"time"
)

// BotEventBodyMaxBytes caps the `body` field on bot-events records so a
// noisy Q&A reply (multi-KB body) cannot blow up the jsonl file size.
// Mirrors metrics.BotEventBodyMaxBytes — the truncation policy did not
// change in the SQLite → jsonl move.
const BotEventBodyMaxBytes = 4096

// BotEventRecord is the on-disk jsonl shape for a bot-events row.
// Field names mirror the SQLite columns; ID is not persisted because
// jsonl readers reconstruct ordering from (At, line offset). The
// pre-migration SQLite ID is preserved in `LegacyID` on records
// exported by MigrateBotEvents so a UI deep-link can still resolve to
// the historical row.
type BotEventRecord struct {
	ThreadKey string `json:"thread_key"`
	Event     string `json:"event"`
	Body      string `json:"body,omitempty"`
	Actor     string `json:"actor,omitempty"`
	CommentID int64  `json:"comment_id,omitempty"`
	At        string `json:"at"`
	LegacyID  int64  `json:"legacy_id,omitempty"`
}

// AppendBotEvent writes one bot-events record. The thread_key on the
// record is sanitized for the on-disk sub-key but kept verbatim inside
// the jsonl so readers can still group by canonical thread_key without
// reversing the sanitization rule.
//
// `body` longer than BotEventBodyMaxBytes is truncated with a `…` tail
// so callers do not have to police comment-sized payloads themselves.
// `At` defaults to time.Now().UTC().Format(time.RFC3339Nano) when
// empty.
func (l *Log) AppendBotEvent(ctx context.Context, r BotEventRecord) error {
	if l == nil {
		return nil
	}
	_ = ctx
	if r.ThreadKey == "" || r.Event == "" {
		return fmt.Errorf("eventlog: bot-events: thread_key and event are required")
	}
	if r.At == "" {
		r.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if len(r.Body) > BotEventBodyMaxBytes {
		const ellipsis = "…"
		r.Body = r.Body[:BotEventBodyMaxBytes-len(ellipsis)] + ellipsis
	}
	sub := SanitizeThreadKey(r.ThreadKey)
	return l.appendBot(sub, r)
}

// ListBotEvents returns records for threadKey ordered by At DESC. limit
// <= 0 means no cap. Used by the Issues detail timeline.
//
// The scan walks the per-thread subtree (so cross-thread traffic does
// not affect the read cost) and returns matching records from every
// jsonl/jsonl.gz file in that subtree.
func (l *Log) ListBotEvents(ctx context.Context, threadKey string, limit int) ([]BotEventRecord, error) {
	if l == nil || threadKey == "" {
		return nil, nil
	}
	sub := SanitizeThreadKey(threadKey)
	dir := filepath.Join(l.root, CategoryBotEvents, sub)
	files, err := listDateFiles(dir, "", "")
	if err != nil {
		return nil, err
	}
	var out []BotEventRecord
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		recs, err := readBotEventsFile(p, threadKey)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		// Stable tiebreaker: higher legacy_id (= later SQLite row) first.
		return out[i].LegacyID > out[j].LegacyID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// HasBotEventForThread reports whether at least one record exists for
// threadKey. Mirrors metrics.Store.HasBotEventForThread.
func (l *Log) HasBotEventForThread(ctx context.Context, threadKey string) (bool, error) {
	if l == nil || threadKey == "" {
		return false, nil
	}
	sub := SanitizeThreadKey(threadKey)
	dir := filepath.Join(l.root, CategoryBotEvents, sub)
	files, err := listDateFiles(dir, "", "")
	if err != nil {
		return false, err
	}
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		found, err := scanBotEventsFile(p, threadKey, "")
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// HasBotEventOfType reports whether at least one record with event ==
// eventType exists for threadKey. Mirrors metrics.Store.HasBotEventOfType.
func (l *Log) HasBotEventOfType(ctx context.Context, threadKey, eventType string) (bool, error) {
	if l == nil || threadKey == "" || eventType == "" {
		return false, nil
	}
	sub := SanitizeThreadKey(threadKey)
	dir := filepath.Join(l.root, CategoryBotEvents, sub)
	files, err := listDateFiles(dir, "", "")
	if err != nil {
		return false, err
	}
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		found, err := scanBotEventsFile(p, threadKey, eventType)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// LastBotEventAt returns the latest `At` timestamp recorded for
// threadKey, or "" when no record exists. Used by daemon startup to
// backfill bot_threads.last_event_at after the SQLite → jsonl
// migration.
func (l *Log) LastBotEventAt(ctx context.Context, threadKey string) (string, error) {
	if l == nil || threadKey == "" {
		return "", nil
	}
	sub := SanitizeThreadKey(threadKey)
	dir := filepath.Join(l.root, CategoryBotEvents, sub)
	files, err := listDateFiles(dir, "", "")
	if err != nil {
		return "", err
	}
	var newest string
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		ts, err := maxBotEventAtInFile(p, threadKey)
		if err != nil {
			return "", err
		}
		if ts > newest {
			newest = ts
		}
	}
	return newest, nil
}

// readBotEventsFile reads one jsonl file and returns records whose
// ThreadKey matches. The thread_key filter is defensive: the sub-key
// already partitions per thread, but a stray cross-thread write would
// be silently filtered.
func readBotEventsFile(path, threadKey string) ([]BotEventRecord, error) {
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = closer.Close() }()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var out []BotEventRecord
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec BotEventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.ThreadKey != threadKey {
			continue
		}
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("eventlog: scan %s: %w", path, err)
	}
	return out, nil
}

// scanBotEventsFile is the fast-exit variant of readBotEventsFile: it
// returns true as soon as the first matching record is encountered.
// When eventType is empty, any record for threadKey matches.
func scanBotEventsFile(path, threadKey, eventType string) (bool, error) {
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = closer.Close() }()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec BotEventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.ThreadKey != threadKey {
			continue
		}
		if eventType != "" && rec.Event != eventType {
			continue
		}
		return true, nil
	}
	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("eventlog: scan %s: %w", path, err)
	}
	return false, nil
}

// maxBotEventAtInFile returns the lexicographic max `At` for records
// matching threadKey, or "" when none match. Used by LastBotEventAt.
func maxBotEventAtInFile(path, threadKey string) (string, error) {
	r, closer, err := openJSONLReader(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = closer.Close() }()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var newest string
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec BotEventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.ThreadKey != threadKey {
			continue
		}
		if rec.At > newest {
			newest = rec.At
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("eventlog: scan %s: %w", path, err)
	}
	return newest, nil
}
