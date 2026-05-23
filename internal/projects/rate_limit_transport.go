package projects

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// RateLimitSink persists GitHub API rate limit observations. Implemented by
// metrics.Store; tests may stub it with a no-op or recording implementation.
type RateLimitSink interface {
	UpsertGitHubRateLimit(ctx context.Context, resource string, limit, remaining int, resetAt time.Time) error
}

// RateLimitCapturingTransport wraps a base RoundTripper and, after each
// successful response, extracts GitHub's X-RateLimit-* headers and forwards
// them to Sink. The request and response are never modified.
//
// Responses without X-RateLimit-Limit / X-RateLimit-Remaining /
// X-RateLimit-Reset headers are passed through silently (non-GitHub
// endpoints, cached responses, etc.). X-RateLimit-Resource defaults to
// "core" when the header is absent, matching GitHub REST API behaviour.
//
// Sink errors are ignored — observability is best-effort and must never
// abort a business operation.
type RateLimitCapturingTransport struct {
	Base http.RoundTripper
	Sink RateLimitSink
}

func (t *RateLimitCapturingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.Base.RoundTrip(req)
	if err != nil || resp == nil || t.Sink == nil {
		return resp, err
	}

	limitStr := resp.Header.Get("X-RateLimit-Limit")
	remainingStr := resp.Header.Get("X-RateLimit-Remaining")
	resetStr := resp.Header.Get("X-RateLimit-Reset")
	if limitStr == "" || remainingStr == "" || resetStr == "" {
		return resp, nil
	}

	resource := resp.Header.Get("X-RateLimit-Resource")
	if resource == "" {
		resource = "core"
	}

	limit, errL := strconv.Atoi(limitStr)
	remaining, errR := strconv.Atoi(remainingStr)
	resetUnix, errReset := strconv.ParseInt(resetStr, 10, 64)
	if errL != nil || errR != nil || errReset != nil {
		return resp, nil
	}

	resetAt := time.Unix(resetUnix, 0)
	_ = t.Sink.UpsertGitHubRateLimit(req.Context(), resource, limit, remaining, resetAt)

	return resp, nil
}
