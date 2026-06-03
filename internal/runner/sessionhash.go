package runner

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

// HashSessionID returns the first 8 hex characters of the SHA-256 of
// sessionID. Returns "" when sessionID is empty so callers can skip footer
// attachment for sessions that have not been resolved yet.
func HashSessionID(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(sessionID))
	return fmt.Sprintf("%x", sum[:4])
}

// HashJobID returns the first 8 hex characters of the SHA-256 of the
// concatenation of itemID, attempt, and startedAt Unix seconds, formatted as
// "itemID:attempt:unixSec". Returns "" when itemID is empty so callers can
// skip footer attachment for runs where the item ID is not yet known.
//
// Unlike HashSessionID (which hashes an opaque Claude pool session string),
// HashJobID produces a stable identifier for a specific runner job attempt so
// pre-claude comments can carry the same footer across retries.
func HashJobID(itemID string, attempt int, startedAt time.Time) string {
	if itemID == "" {
		return ""
	}
	key := fmt.Sprintf("%s:%d:%d", itemID, attempt, startedAt.Unix())
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%x", sum[:4])
}

// AppendSessionFooter appends a Markdown footer that identifies the
// originating session to body. The footer is idempotent — if the same footer
// is already present, body is returned unchanged. When sessionID is empty,
// body is returned unchanged (no footer).
//
// Footer format: \n\n<sub>session: `<8-char-hash>`</sub>
func AppendSessionFooter(body, sessionID string) string {
	hash := HashSessionID(sessionID)
	if hash == "" {
		return body
	}
	footer := "\n\n<sub>session: `" + hash + "`</sub>"
	if strings.HasSuffix(body, footer) {
		return body
	}
	return body + footer
}
