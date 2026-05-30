package runner

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIsSessionLimitResponse_ErrorMaxTurnsSubtype asserts the primary signal:
// Claude CLI's canonical subtype="error_max_turns" with is_error=true is a
// session limit regardless of the result text.
func TestIsSessionLimitResponse_ErrorMaxTurnsSubtype(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Session limit reached","usage":{"input_tokens":195000,"output_tokens":1}}`)
	assert.True(t, isSessionLimitResponse(raw), "subtype=error_max_turns must be detected as session limit")
}

// TestIsSessionLimitResponse_TextFallback_Maximum asserts the text-based
// fallback when the subtype field is absent: result text containing "session"
// and "maximum" is recognised as a session limit.
func TestIsSessionLimitResponse_TextFallback_Maximum(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"Session has reached maximum context length for this conversation."}`)
	assert.True(t, isSessionLimitResponse(raw), "session+maximum text must be detected as session limit")
}

// TestIsSessionLimitResponse_TextFallback_Length asserts the text-based
// fallback where the phrase includes "session" and "length".
func TestIsSessionLimitResponse_TextFallback_Length(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"This session has exceeded the maximum allowed length."}`)
	assert.True(t, isSessionLimitResponse(raw), "session+length text must be detected as session limit")
}

// TestIsSessionLimitResponse_TextFallback_Limit asserts the text-based
// fallback where the phrase includes "session" and "limit".
func TestIsSessionLimitResponse_TextFallback_Limit(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"Session limit exceeded."}`)
	assert.True(t, isSessionLimitResponse(raw), "session+limit text must be detected as session limit")
}

// TestIsSessionLimitResponse_NonSessionLimitError asserts that a generic
// is_error=true that does not match session-limit patterns is NOT detected
// as a session limit — only session limit turns are exempt from quota counting.
func TestIsSessionLimitResponse_NonSessionLimitError(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"An unexpected error occurred during processing."}`)
	assert.False(t, isSessionLimitResponse(raw), "generic error must NOT be detected as session limit")
}

// TestIsSessionLimitResponse_SuccessResult asserts that a normal successful
// result (is_error=false) is never treated as a session limit.
func TestIsSessionLimitResponse_SuccessResult(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"Hello world","usage":{"input_tokens":100,"output_tokens":20}}`)
	assert.False(t, isSessionLimitResponse(raw), "success result must not be detected as session limit")
}

// TestIsSessionLimitResponse_Auth401 asserts that HTTP 401 errors
// (api_error_status=401, is_error=true) are NOT session limits — they are
// handled by the auth-retry path (ErrClaudeAuth401) independently.
func TestIsSessionLimitResponse_Auth401(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"api_error_status":401,"result":"Failed to authenticate. API Error: 401 Invalid authentication credentials"}`)
	assert.False(t, isSessionLimitResponse(raw), "auth 401 must NOT be detected as session limit")
}

// TestIsSessionLimitResponse_OtherAPIError asserts that non-401 HTTP errors
// with api_error_status set are NOT session limits either.
func TestIsSessionLimitResponse_OtherAPIError(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"api_error_status":403,"result":"Forbidden"}`)
	assert.False(t, isSessionLimitResponse(raw), "api error with status code must NOT be detected as session limit")
}

// TestIsSessionLimitResponse_EmptyInput asserts that empty/nil bytes do not
// panic and return false.
func TestIsSessionLimitResponse_EmptyInput(t *testing.T) {
	assert.False(t, isSessionLimitResponse(nil))
	assert.False(t, isSessionLimitResponse([]byte{}))
}

// TestIsSessionLimitResponse_MalformedJSON asserts that invalid JSON does
// not panic and returns false.
func TestIsSessionLimitResponse_MalformedJSON(t *testing.T) {
	assert.False(t, isSessionLimitResponse([]byte(`not-json`)))
}

// TestErrClaudeSessionLimit_WrapsWithErrorsIs asserts that ErrClaudeSessionLimit
// can be wrapped with %w and unwrapped with errors.Is — the dispatch.go
// error-switch uses errors.Is for sentinel matching.
func TestErrClaudeSessionLimit_WrapsWithErrorsIs(t *testing.T) {
	wrapped := fmt.Errorf("runner context: %w", ErrClaudeSessionLimit)
	assert.True(t, errors.Is(wrapped, ErrClaudeSessionLimit), "errors.Is must find the wrapped sentinel")
}
