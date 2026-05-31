package sessionlimit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// --- IsResultSessionLimit ---

func TestIsResultSessionLimit_ErrorMaxTurnsSubtype(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Session limit reached","usage":{"input_tokens":195000,"output_tokens":1}}`)
	assert.True(t, IsResultSessionLimit(raw), "subtype=error_max_turns must be detected")
}

func TestIsResultSessionLimit_IsErrorTextFallback_Maximum(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"Session has reached maximum context length."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=true session+maximum must be detected")
}

func TestIsResultSessionLimit_IsErrorTextFallback_Limit(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"Session limit exceeded."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=true session+limit must be detected")
}

func TestIsResultSessionLimit_IsErrorTextFallback_Length(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"This session has exceeded the maximum allowed length."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=true session+length must be detected")
}

func TestIsResultSessionLimit_IsError_Auth401_Excluded(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"api_error_status":401,"result":"Failed to authenticate."}`)
	assert.False(t, IsResultSessionLimit(raw), "auth 401 must NOT be detected")
}

func TestIsResultSessionLimit_IsError_OtherAPIError_Excluded(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"api_error_status":403,"result":"Forbidden"}`)
	assert.False(t, IsResultSessionLimit(raw), "api_error_status 403 must NOT be detected")
}

func TestIsResultSessionLimit_IsError_GenericError_NotMatched(t *testing.T) {
	raw := []byte(`{"type":"result","is_error":true,"result":"An unexpected error occurred."}`)
	assert.False(t, IsResultSessionLimit(raw), "generic is_error=true must NOT be detected")
}

// is_error=false text-only cases (new in #515)

func TestIsResultSessionLimit_TextOnly_ContextWindowFull(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"The context window is full. I cannot continue this conversation."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false context window full must be detected")
}

func TestIsResultSessionLimit_TextOnly_MaximumContextLength(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"This conversation has reached the maximum context length."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false maximum context length must be detected")
}

func TestIsResultSessionLimit_TextOnly_ContextLengthLimit(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"I've reached the context length limit for this conversation."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false context length limit must be detected")
}

func TestIsResultSessionLimit_TextOnly_SessionLimitReached(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"The session limit has been reached. Please start a new conversation."}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false session limit reached must be detected")
}

func TestIsResultSessionLimit_TextOnly_Japanese_Context(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"コンテキスト長の上限に達しました。新しい会話を開始してください。"}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false Japanese context limit must be detected")
}

func TestIsResultSessionLimit_TextOnly_Japanese_Session(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"セッションの上限に達しました。"}`)
	assert.True(t, IsResultSessionLimit(raw), "is_error=false Japanese session limit must be detected")
}

// Negative cases for is_error=false

func TestIsResultSessionLimit_TextOnly_NormalReply_NotMatched(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"Hello, I can help you with that!"}`)
	assert.False(t, IsResultSessionLimit(raw), "normal success reply must NOT be detected")
}

func TestIsResultSessionLimit_TextOnly_WillNotExceedSessionLimit(t *testing.T) {
	raw := []byte(`{"type":"result","subtype":"success","is_error":false,"result":"I will not exceed the session limit you set."}`)
	assert.False(t, IsResultSessionLimit(raw), "'I will not exceed the session limit' must NOT be detected")
}

func TestIsResultSessionLimit_Empty(t *testing.T) {
	assert.False(t, IsResultSessionLimit(nil))
	assert.False(t, IsResultSessionLimit([]byte{}))
}

func TestIsResultSessionLimit_MalformedJSON(t *testing.T) {
	assert.False(t, IsResultSessionLimit([]byte(`not-json`)))
}

// --- IsTextSessionLimit ---

func TestIsTextSessionLimit_ContextWindowFull(t *testing.T) {
	assert.True(t, IsTextSessionLimit("The context window is full."))
}

func TestIsTextSessionLimit_ContextWindowLimit(t *testing.T) {
	assert.True(t, IsTextSessionLimit("Context window limit reached."))
}

func TestIsTextSessionLimit_ContextWindowMaximum(t *testing.T) {
	assert.True(t, IsTextSessionLimit("The context window has reached its maximum."))
}

func TestIsTextSessionLimit_MaximumContextLength(t *testing.T) {
	assert.True(t, IsTextSessionLimit("I've reached the maximum context length for this conversation."))
}

func TestIsTextSessionLimit_ContextLengthLimit(t *testing.T) {
	assert.True(t, IsTextSessionLimit("I've hit the context length limit."))
}

func TestIsTextSessionLimit_ContextLengthExceeded(t *testing.T) {
	assert.True(t, IsTextSessionLimit("The context length has been exceeded."))
}

func TestIsTextSessionLimit_ContextLimit(t *testing.T) {
	assert.True(t, IsTextSessionLimit("I cannot continue, I've reached the context limit."))
}

func TestIsTextSessionLimit_SessionLimitReached(t *testing.T) {
	assert.True(t, IsTextSessionLimit("The session limit has been reached."))
}

func TestIsTextSessionLimit_SessionLimitExceeded(t *testing.T) {
	assert.True(t, IsTextSessionLimit("Session limit exceeded. Please start a new conversation."))
}

func TestIsTextSessionLimit_SessionMaximumLength(t *testing.T) {
	assert.True(t, IsTextSessionLimit("The session has exceeded its maximum length."))
}

func TestIsTextSessionLimit_Japanese_ContextLimit(t *testing.T) {
	assert.True(t, IsTextSessionLimit("コンテキスト長の上限に達しました。"))
}

func TestIsTextSessionLimit_Japanese_ContextFull(t *testing.T) {
	assert.True(t, IsTextSessionLimit("コンテキストがいっぱいになりました。"))
}

func TestIsTextSessionLimit_Japanese_SessionLimit(t *testing.T) {
	assert.True(t, IsTextSessionLimit("セッションの上限に達しました。"))
}

// Negative cases — must NOT be detected as session limit

func TestIsTextSessionLimit_NormalText(t *testing.T) {
	assert.False(t, IsTextSessionLimit("Hello, I can help you with that!"))
}

func TestIsTextSessionLimit_WillNotExceedSessionLimit(t *testing.T) {
	assert.False(t, IsTextSessionLimit("I will not exceed the session limit you set."))
}

func TestIsTextSessionLimit_SingleWordLimit(t *testing.T) {
	assert.False(t, IsTextSessionLimit("This has a limit."))
}

func TestIsTextSessionLimit_SingleWordSession(t *testing.T) {
	assert.False(t, IsTextSessionLimit("This is a session."))
}

func TestIsTextSessionLimit_Empty(t *testing.T) {
	assert.False(t, IsTextSessionLimit(""))
}

func TestIsTextSessionLimit_RateLimitUnrelated(t *testing.T) {
	assert.False(t, IsTextSessionLimit("The API rate limit was exceeded for this request."))
}

func TestIsTextSessionLimit_TableDriven(t *testing.T) {
	cases := []struct {
		text string
		want bool
		desc string
	}{
		// Positive
		{"The context window is full.", true, "context window full"},
		{"Context window limit exceeded.", true, "context window limit"},
		{"reached the maximum context length", true, "maximum context length"},
		{"I've reached the context length limit", true, "context length limit"},
		{"context limit reached", true, "context limit"},
		{"session limit reached", true, "session limit reached"},
		{"session limit exceeded", true, "session limit exceeded"},
		{"session has exceeded its maximum length", true, "session maximum length"},
		{"コンテキストの上限に達しました", true, "ja context limit"},
		{"コンテキストがいっぱいです", true, "ja context full"},
		{"セッションの上限に達しました", true, "ja session limit"},
		// Negative
		{"I will not exceed the session limit", false, "negative: won't exceed session limit"},
		{"The rate limit was hit", false, "negative: rate limit only"},
		{"session created", false, "negative: session only"},
		{"This is the context for our discussion", false, "negative: context only"},
		{"", false, "negative: empty"},
		{"normal assistant response about coding", false, "negative: normal text"},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			got := IsTextSessionLimit(tc.text)
			assert.Equal(t, tc.want, got, "IsTextSessionLimit(%q)", tc.text)
		})
	}
}
