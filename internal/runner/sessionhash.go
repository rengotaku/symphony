package runner

import (
	"crypto/sha256"
	"fmt"
	"strings"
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
