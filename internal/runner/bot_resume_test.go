package runner

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSessionJSONLExists covers the fail-safe path of RunBotResume: when the
// session jsonl does not yet exist on disk, RunBotResume must fall back to a
// fresh session (--session-id) instead of failing the run. This guard exists
// because pool processes can die before the first turn has ever flushed to
// the transcript file (PoC #233; #234).
func TestSessionJSONLExists(t *testing.T) {
	dir := t.TempDir()

	t.Run("empty dir returns false", func(t *testing.T) {
		assert.False(t, sessionJSONLExists("", "sess-1"))
		assert.False(t, sessionJSONLExists(dir, ""))
	})

	t.Run("missing file returns false", func(t *testing.T) {
		assert.False(t, sessionJSONLExists(dir, "missing"))
	})

	t.Run("zero-byte file returns false", func(t *testing.T) {
		p := filepath.Join(dir, "empty.jsonl")
		require.NoError(t, os.WriteFile(p, nil, 0o600))
		assert.False(t, sessionJSONLExists(dir, "empty"),
			"a 0-byte transcript means claude never finished even one user turn — treat as fresh session")
	})

	t.Run("non-empty file returns true", func(t *testing.T) {
		p := filepath.Join(dir, "real.jsonl")
		require.NoError(t, os.WriteFile(p, []byte(`{"type":"user"}`+"\n"), 0o600))
		assert.True(t, sessionJSONLExists(dir, "real"))
	})
}

// TestWriteStreamJSONUserMessage covers the stdin write contract for the
// stream-json bidirectional mode used by RunBotResume: exactly one
// newline-terminated JSON user message followed by Close(), so claude
// processes the auto-inject + our prompt and exits cleanly (PoC #233).
func TestWriteStreamJSONUserMessage(t *testing.T) {
	t.Run("writes one JSON line and closes the pipe", func(t *testing.T) {
		var buf bytes.Buffer
		w := &closeTracker{Writer: &buf}

		require.NoError(t, writeStreamJSONUserMessage(w, "hello world"))

		assert.True(t, w.closed, "stdin must be closed so claude sees EOF and exits")
		out := buf.String()
		assert.True(t, bytes.HasSuffix(buf.Bytes(), []byte("\n")),
			"stream-json input requires newline-delimited messages")
		assert.Contains(t, out, `"type":"user"`)
		assert.Contains(t, out, `"role":"user"`)
		assert.Contains(t, out, `"content":"hello world"`)
	})

	t.Run("close is still attempted on write error", func(t *testing.T) {
		w := &closeTracker{Writer: errWriter{}}
		err := writeStreamJSONUserMessage(w, "x")
		assert.Error(t, err)
		assert.True(t, w.closed, "Close() must run even when Write fails")
	})
}

type closeTracker struct {
	io.Writer
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

type errWriter struct{}

func (errWriter) Write(_ []byte) (int, error) { return 0, io.ErrShortWrite }
